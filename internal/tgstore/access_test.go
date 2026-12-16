package tgstore

import (
	"context"
	"github.com/gotd/td/tg"
	"testing"
)

type fakeChannel struct{ result *tg.MessagesChatFull }

func (f fakeChannel) ChannelsGetFullChannel(ctx context.Context, c tg.InputChannelClass) (*tg.MessagesChatFull, error) {
	return f.result, nil
}
func TestCheckChannelAgainstTelegram(t *testing.T) {
	old := &tg.Channel{ID: 55, Broadcast: true, Creator: true, AccessHash: 10}
	for _, test := range []struct {
		left, public bool
		ttl          int
		ok           bool
	}{{false, false, 0, true}, {true, false, 0, false}, {false, true, 0, false}, {false, false, 10, false}} {
		current := &tg.Channel{ID: 55, Broadcast: true, Left: test.left, AccessHash: 11}
		if test.public {
			current.Username = "public"
		}
		cli := fakeChannel{&tg.MessagesChatFull{FullChat: &tg.ChannelFull{ID: 55, TTLPeriod: test.ttl}, Chats: []tg.ChatClass{current}}}
		channels := map[int64]*tg.Channel{55: old}
		if err := checkStorage(t.Context(), cli, channels, 55); err != nil {
			t.Fatal(err)
		}
		if ch := channels[55]; (ch != nil) != test.ok || ch != nil && (ch.Creator || ch.AccessHash != 11) {
			t.Fatal(test, ch)
		}
	}
}
