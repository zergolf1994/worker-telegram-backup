package tgstore

import (
	"errors"
	"io/fs"
	"testing"

	"github.com/gotd/td/tg"
)

func TestMessageGuard(t *testing.T) {
	if _, err := checkMessage(&tg.MessageEmpty{ID: 123}, 123, "x"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	m := &tg.Message{ID: 123, Message: "TGB1 x", Media: &tg.MessageMediaDocument{Document: &tg.Document{ID: 23}}}
	if doc, err := checkMessage(m, 123, "x"); err != nil || doc.ID != 23 {
		t.Fatal("expected document", err)
	}
	if _, err := checkMessage(m, 124, "x"); err == nil {
		t.Fatal("wrong ID")
	}
	if _, err := checkMessage(m, 123, "y"); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatal("unexpected caption must block deletion")
	}
}

func TestRouteCategories(t *testing.T) {
	for _, processed := range []int64{101, 202} {
		s := &Store{channels: make(map[string]*tg.Channel)}
		for _, id := range []int64{101, 202, 303} {
			s.bind(&tg.Channel{ID: id}, 101, processed)
		}
		if len(s.channels) != 2 || s.channels["source"].ID != 101 || s.channels["processed"].ID != processed {
			t.Fatal("wrong channel mapping", s.channels)
		}
		if s.SharedChannel() != (processed == 101) {
			t.Fatal("wrong topology")
		}
	}
}

func TestPrivateChannel(t *testing.T) {
	c := &tg.Channel{ID: 5, Creator: true, Broadcast: true}
	if !eligible(c) {
		t.Fatal("creator can't post")
	}
	c.Usernames = []tg.Username{{Active: true, Username: "visible"}}
	if eligible(c) {
		t.Fatal("public channel")
	}
	c.Usernames = nil
	c.Creator = false
	c.AdminRights.PostMessages = true
	if eligible(c) {
		t.Fatal("no delete permission")
	}
	c.AdminRights.DeleteMessages = true
	if !eligible(c) {
		t.Fatal("private admin")
	}
}

func TestAutoDelete(t *testing.T) {
	if !persistent(&tg.Dialog{}) || persistent(&tg.Dialog{TTLPeriod: 86400}) {
		t.Fatal("auto-delete channels are unsafe")
	}
}

func TestSentMessageID(t *testing.T) {
	u := &tg.Updates{Updates: []tg.UpdateClass{
		&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 20, Message: "something else"}},
		&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 21, Message: "TGB1 backup", PeerID: &tg.PeerChannel{ChannelID: 42}}},
	}}
	if id, err := sentID(u, 99, 42, "backup"); err != nil || id != 21 {
		t.Fatal("wrong sent message", id, err)
	}
	if _, err := sentID(u, 99, 88, "backup"); err == nil {
		t.Fatal("accepted another channel")
	}
	u.Updates = append(u.Updates, &tg.UpdateMessageID{ID: 23, RandomID: 99})
	if id, err := sentID(u, 99, 42, "backup"); err != nil || id != 23 {
		t.Fatal("must prioritize randomID", id, err)
	}
}
