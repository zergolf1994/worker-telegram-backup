package tgstore

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"regexp"
	"strings"
	"time"

	"github.com/gotd/td/telegram/query/messages"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"

	"worker-telegram-backup/internal/backup"
)

const prefix = "TGB1 "

var manifest = regexp.MustCompile("^TGB1 [a-f0-9]{32}\\.json$")

func (s *Store) Put(ctx context.Context, channel, key, name string, size int64, data io.Reader) (backup.Receipt, error) {
	return putDocument(ctx, s.client.API(), s.channels[channel], key, name, size, data, s.client.Uploader())
}

func putDocument(ctx context.Context, api *tg.Client, ch *tg.Channel, key, name string, size int64, data io.Reader, up *uploader.Uploader) (backup.Receipt, error) {
	publish, err := stageDocument(ctx, api, ch, key, name, size, data, up)
	if err != nil {
		return backup.Receipt{}, err
	}
	return publish(ctx)
}

type uploadThreadsKey struct{}

func stageDocument(ctx context.Context, api *tg.Client, ch *tg.Channel, key, name string, size int64, data io.Reader, up *uploader.Uploader) (backup.PublishPart, error) {
	target, _ := ctx.Value(uploadKey{}).(*dcUpload)
	if target != nil {
		up = uploader.NewUploader(target.rpc)
	}
	threads, _ := ctx.Value(uploadThreadsKey{}).(int)
	if threads == 0 {
		threads = 3
	}
	file, err := up.WithThreads(threads).Upload(ctx, uploader.NewUpload(name, data, size))
	if err != nil {
		return nil, target.failure("อัปโหลดข้อมูล", err)
	}
	return func(ctx context.Context) (backup.Receipt, error) {
		media, err := target.prepare(ctx, ch, &tg.InputMediaUploadedDocument{
			File: file, ForceFile: true, MimeType: "application/octet-stream",
			Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: name}},
		})
		if err != nil {
			return backup.Receipt{}, err
		}
		var buf [8]byte
		if _, err = rand.Read(buf[:]); err != nil {
			return backup.Receipt{}, err
		}
		randomID := int64(binary.LittleEndian.Uint64(buf[:]))
		res, err := api.MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{
			Peer: ch.AsInputPeer(), Silent: true, Message: prefix + key, RandomID: randomID, Media: media,
		})
		if err != nil {
			return backup.Receipt{}, target.failure("โพสต์เอกสารลงแชนแนล", err)
		}
		id, err := sentID(res, randomID, ch.ID, key)
		if err != nil {
			return backup.Receipt{}, target.failure("ยืนยันข้อความในแชนแนล", err)
		}
		// Never substitute the requested DC or the intermediate upload result.
		dc := sentDC(res, id, ch.ID, key)
		if dc == 0 && !strings.HasSuffix(key, ".json") {
			check, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			if ids, err := lookupDC(check, api, ch, []backup.DocumentRef{{ID: id, Key: key}}); err == nil {
				dc = ids[0]
			}
		}
		return backup.Receipt{MessageID: id, DCID: dc}, nil
	}, nil
}

// Several independent events may be bundled in a single response.
func sentID(res tg.UpdatesClass, randomID, channelID int64, key string) (int64, error) {
	var updates []tg.UpdateClass
	switch u := res.(type) {
	case *tg.UpdateShortSentMessage:
		if u.ID > 0 {
			return int64(u.ID), nil
		}
	case *tg.UpdateShort:
		updates = []tg.UpdateClass{u.Update}
	case interface{ GetUpdates() []tg.UpdateClass }:
		updates = u.GetUpdates()
	}
	var candidate int64
	for _, update := range updates {
		switch v := update.(type) {
		case *tg.UpdateMessageID:
			if v.RandomID == randomID && v.ID > 0 {
				return int64(v.ID), nil
			}
		case *tg.UpdateNewChannelMessage:
			m, ok := v.Message.(*tg.Message)
			if !ok || m.Message != prefix+key {
				continue
			}
			if peer, ok := m.PeerID.(*tg.PeerChannel); ok && peer.ChannelID == channelID {
				candidate = int64(m.ID)
			}
		}
	}
	if candidate > 0 {
		return candidate, nil
	}
	return 0, errors.New("could not confirm sent Telegram message ID")
}

// Never touch an unrelated document, even if a local index references its ID.
func checkMessage(m tg.MessageClass, id int64, key string) (*tg.Document, error) {
	if _, ok := m.(*tg.MessageEmpty); ok {
		return nil, fs.ErrNotExist
	}
	msg, ok := m.(*tg.Message)
	if !ok || int64(msg.ID) != id || msg.Message != prefix+key {
		return nil, errors.New("backup message ID or caption mismatch")
	}
	media, ok := msg.Media.(*tg.MessageMediaDocument)
	if !ok {
		return nil, errors.New("missing backup document")
	}
	doc, ok := media.Document.(*tg.Document)
	if !ok {
		return nil, errors.New("unavailable backup document")
	}
	return doc, nil
}

func (s *Store) document(ctx context.Context, channel, key string, id int64) (*tg.Document, error) {
	res, err := s.client.API().ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
		Channel: s.channels[channel].AsInput(), ID: []tg.InputMessageClass{&tg.InputMessageID{ID: int(id)}},
	})
	if err != nil {
		return nil, err
	}
	v, ok := res.AsModified()
	if !ok {
		return nil, errors.New("unexpected Telegram response")
	}
	if len(v.GetMessages()) == 0 {
		return nil, fs.ErrNotExist
	}
	return checkMessage(v.GetMessages()[0], id, key)
}

func (s *Store) DownloadLimit() int { return s.limit }

// Each benchmark round has its own thread count. Keep the live client and
// adaptive scheduler shared so the configured request ceiling still applies.
func (s *Store) WithDownloadThreads(threads int) backup.Store {
	round := *s
	round.threads = threads
	return &round
}

func (s *Store) Get(ctx context.Context, channel, key string, id int64, dst io.Writer) error {
	doc, err := s.document(ctx, channel, key, id)
	if err != nil {
		return err
	}
	b := s.client.Download(doc.AsInputDocumentFileLocation("")).WithScheduler(s.restores)
	return downloadDocument(ctx, b, doc.Size, s.threads, dst)
}

func (s *Store) Delete(ctx context.Context, channel, key string, id int64) error {
	_, err := s.document(ctx, channel, key, id)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = s.client.API().ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{
		Channel: s.channels[channel].AsInput(), ID: []int{int(id)},
	})
	return err
}

func (s *Store) Manifests(ctx context.Context, visit func(string, string, int64) error) error {
	for channel, ch := range s.channels {
		if channel == "processed" && s.SharedChannel() {
			continue // The source history already includes both categories.
		}
		err := messages.NewQueryBuilder(s.client.API()).GetHistory(ch.AsInputPeer()).ForEach(ctx, func(_ context.Context, e messages.Elem) error {
			msg, ok := e.Msg.(*tg.Message)
			if !ok || !manifest.MatchString(msg.Message) {
				return nil
			}
			return visit(channel, strings.TrimPrefix(msg.Message, prefix), int64(msg.ID))
		})
		if err != nil {
			return err
		}
	}
	return nil
}
