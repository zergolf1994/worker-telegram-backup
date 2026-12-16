package tgstore

import (
	"context"
	"fmt"
	"testing"

	"github.com/gotd/td/tg"
	"worker-telegram-backup/internal/backup"
)

func dcMessage(id, dc int, key string) *tg.Message {
	return &tg.Message{ID: id, PeerID: &tg.PeerChannel{ChannelID: 12}, Message: prefix + key,
		Media: &tg.MessageMediaDocument{Document: &tg.Document{DCID: dc}}}
}

func TestDCSentMedia(t *testing.T) {
	updates := &tg.Updates{Updates: []tg.UpdateClass{
		&tg.UpdateNewChannelMessage{Message: dcMessage(14, 2, "other")},
		&tg.UpdateNewChannelMessage{Message: dcMessage(15, 5, "match")},
	}}
	if dc := sentDC(updates, 15, 12, "match"); dc != 5 {
		t.Fatal(dc)
	}
	if dc := sentDC(updates, 15, 11, "match"); dc != 0 {
		t.Fatal("wrong peer", dc)
	}
	if dc := sentDC(updates, 15, 12, "other"); dc != 0 {
		t.Fatal("wrong caption", dc)
	}
	if dc := sentDC(&tg.UpdateShortSentMessage{ID: 15, Media: dcMessage(15, 4, "match").Media}, 15, 12, "match"); dc != 4 {
		t.Fatal(dc)
	}
	if dc := sentDC(&tg.Updates{}, 15, 12, "match"); dc != 0 {
		t.Fatal(dc)
	}
}

type dcMessages struct{ calls int }

func (m *dcMessages) ChannelsGetMessages(_ context.Context, req *tg.ChannelsGetMessagesRequest) (tg.MessagesMessagesClass, error) {
	m.calls++
	if len(req.ID) > 100 || len(req.ID) == 0 {
		return nil, fmt.Errorf("bad batch size %d", len(req.ID))
	}
	out := &tg.MessagesMessages{}
	for i := len(req.ID) - 1; i >= 0; i-- {
		id := req.ID[i].(*tg.InputMessageID).ID
		if id == 11 {
			continue
		}
		msg := dcMessage(id, 1+id%5, fmt.Sprint(id))
		msg.Media.(*tg.MessageMediaDocument).Document.(*tg.Document).Size = int64(1000 + id)
		if id == 14 {
			out.Messages = append(out.Messages, &tg.MessageEmpty{ID: id})
			continue
		}
		if id == 12 {
			msg.Message = "different"
		}
		if id == 13 {
			msg.PeerID = &tg.PeerChannel{ChannelID: 99}
		}
		out.Messages = append(out.Messages, msg)
	}
	return out, nil
}

func TestDocumentDCBatches(t *testing.T) {
	client := new(dcMessages)
	refs := make([]backup.DocumentRef, 205)
	for i := range refs {
		refs[i] = backup.DocumentRef{ID: int64(i + 1), Key: fmt.Sprint(i + 1)}
	}
	result, err := lookupDC(context.Background(), client, &tg.Channel{ID: 12}, refs)
	if err != nil || client.calls != 3 || len(result) != 205 {
		t.Fatal(err, client.calls, len(result))
	}
	for i, dc := range result {
		expected := 1 + (i+1)%5
		if i+1 >= 11 && i+1 <= 14 {
			expected = 0
		}
		if dc != expected {
			t.Fatal(i+1, dc, expected)
		}
	}
}

func TestDocumentSizesBeforeRestore(t *testing.T) {
	client := new(dcMessages)
	refs := make([]backup.DocumentRef, 205)
	for i := range refs {
		refs[i] = backup.DocumentRef{ID: int64(i + 1), Key: fmt.Sprint(i + 1)}
	}
	sizes, err := documentSizes(t.Context(), client, &tg.Channel{ID: 12}, refs)
	if err != nil || client.calls != 3 || len(sizes) != 205 {
		t.Fatal(err, client.calls, len(sizes))
	}
	for i, size := range sizes {
		want := int64(1001 + i)
		if i+1 >= 11 && i+1 <= 14 {
			want = -1
		}
		if size != want {
			t.Fatalf("message %d: got %d want %d", i+1, size, want)
		}
	}
}
