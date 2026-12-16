package tgstore

import (
	"context"
	"errors"
	"time"

	"github.com/gotd/td/tg"

	"worker-telegram-backup/internal/backup"
)

var _ backup.DCProvider = (*Store)(nil)

// CurrentDC is the active primary connection, not the storage DC of each file.
func (s *Store) CurrentDC() int { return s.client.Config().ThisDC }

func (s *Store) InspectDC(ctx context.Context) (backup.DCInfo, error) {
	start := time.Now()
	dc, err := s.client.API().HelpGetNearestDC(ctx)
	elapsed := time.Since(start)
	if err != nil {
		return backup.DCInfo{}, err
	}
	return backup.DCInfo{
		Current: dc.ThisDC, Nearest: dc.NearestDC, Country: dc.Country,
		ElapsedMS: elapsed.Milliseconds(), CheckedAt: time.Now().UTC().Format(time.RFC3339),
	}, nil
}

func mediaDC(media tg.MessageMediaClass) int {
	m, ok := media.(*tg.MessageMediaDocument)
	if !ok {
		return 0
	}
	if doc, ok := m.Document.(*tg.Document); ok && doc.DCID > 0 {
		return doc.DCID
	}
	return 0
}

func messageDC(msg tg.MessageClass, id, channelID int64, key string) int {
	m, ok := msg.(*tg.Message)
	if !ok || int64(m.ID) != id || m.Message != prefix+key {
		return 0
	}
	peer, ok := m.PeerID.(*tg.PeerChannel)
	if !ok || peer.ChannelID != channelID {
		return 0
	}
	return mediaDC(m.Media)
}

func sentDC(res tg.UpdatesClass, id, channelID int64, key string) int {
	var updates []tg.UpdateClass
	switch v := res.(type) {
	case *tg.UpdateShortSentMessage:
		if int64(v.ID) == id {
			return mediaDC(v.Media)
		}
	case *tg.UpdateShort:
		updates = []tg.UpdateClass{v.Update}
	case interface{ GetUpdates() []tg.UpdateClass }:
		updates = v.GetUpdates()
	}
	for _, update := range updates {
		if sent, ok := update.(*tg.UpdateNewChannelMessage); ok {
			if n := messageDC(sent.Message, id, channelID, key); n > 0 {
				return n
			}
		}
	}
	return 0
}

type messageReader interface {
	ChannelsGetMessages(context.Context, *tg.ChannelsGetMessagesRequest) (tg.MessagesMessagesClass, error)
}

func (s *Store) LookupDC(ctx context.Context, channel string, refs []backup.DocumentRef) ([]int, error) {
	return lookupDC(ctx, s.client.API(), s.channels[channel], refs)
}

func lookupDC(ctx context.Context, client messageReader, ch *tg.Channel, refs []backup.DocumentRef) ([]int, error) {
	values := make([]int, len(refs))
	err := visitDocuments(ctx, client, ch, refs, func(i int, doc *tg.Document) { values[i] = max(doc.DCID, 0) })
	return values, err
}

func (s *Store) DocumentSizes(ctx context.Context, channel string, refs []backup.DocumentRef) ([]int64, error) {
	return documentSizes(ctx, s.client.API(), s.channels[channel], refs)
}

func documentSizes(ctx context.Context, client messageReader, ch *tg.Channel, refs []backup.DocumentRef) ([]int64, error) {
	sizes := make([]int64, len(refs))
	for i := range sizes {
		sizes[i] = -1
	}
	err := visitDocuments(ctx, client, ch, refs, func(i int, doc *tg.Document) { sizes[i] = doc.Size })
	return sizes, err
}

// Query message metadata in batches without fetching any media. Consumers
// must treat omitted, deleted and unrelated documents as unavailable.
func visitDocuments(ctx context.Context, client messageReader, ch *tg.Channel, refs []backup.DocumentRef, visit func(int, *tg.Document)) error {
	if ch == nil {
		return backup.ErrInvalid
	}
	// The API may omit deleted messages or return a different order.
	const batchSize = 100
	for base := 0; base < len(refs); base += batchSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch := refs[base:min(base+batchSize, len(refs))]
		positions := make(map[int64]int, len(batch))
		ids := make([]tg.InputMessageClass, len(batch))
		for i, ref := range batch {
			positions[ref.ID] = base + i
			ids[i] = &tg.InputMessageID{ID: int(ref.ID)}
		}
		result, err := client.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{Channel: ch.AsInput(), ID: ids})
		if err != nil {
			return err
		}
		modified, ok := result.AsModified()
		if !ok {
			return errors.New("unexpected Telegram response for document check")
		}
		for _, message := range modified.GetMessages() {
			msg, ok := message.(*tg.Message)
			if !ok {
				continue
			}
			peer, ok := msg.PeerID.(*tg.PeerChannel)
			if !ok || peer.ChannelID != ch.ID {
				continue
			}
			i, found := positions[int64(msg.ID)]
			if !found {
				continue
			}
			if doc, err := checkMessage(msg, refs[i].ID, refs[i].Key); err == nil {
				visit(i, doc)
			}
		}
	}
	return nil
}
