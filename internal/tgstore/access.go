package tgstore

import (
	"context"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"sync"
)

type channelReader interface {
	ChannelsGetFullChannel(context.Context, tg.InputChannelClass) (*tg.MessagesChatFull, error)
}

// The account-specific dialog supplies the access hash. Replace cached rights
// with Telegram's latest channel and auto-delete settings, failing closed.
func checkStorage(ctx context.Context, client channelReader, channels map[int64]*tg.Channel, id int64) error {
	old := channels[id]
	if old == nil {
		return nil
	}
	delete(channels, id)
	full, err := client.ChannelsGetFullChannel(ctx, old.AsInput())
	if err != nil {
		if tgerr.Is(err, "CHANNEL_PRIVATE", "CHANNEL_INVALID", "USER_BANNED_IN_CHANNEL") {
			return nil
		}
		return err
	}
	info, ok := full.FullChat.(*tg.ChannelFull)
	if !ok || info.ID != id || info.TTLPeriod != 0 {
		return nil
	}
	for _, item := range full.Chats {
		if ch, ok := item.(*tg.Channel); ok && ch.ID == id && readable(ch) && !ch.Min {
			channels[id] = ch
			break
		}
	}
	return nil
}

// Check the selected storage on each online account. One inaccessible
// account should never prevent eligible accounts from doing their work.
func (m *Manager) Check(ctx context.Context, storage int64) {
	m.mu.Lock()
	var ids []int64
	for id, u := range m.users {
		if u.state == "online" {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() { _ = m.refresh(ctx, id, storage) })
	}
	wg.Wait()
}
