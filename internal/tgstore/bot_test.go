package tgstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"worker-telegram-backup/internal/accounts"
	"worker-telegram-backup/internal/backup"
	"worker-telegram-backup/internal/config"
)

const testBotToken = "123456789:fake_test_token_do_not_use_-A01234567"

type fakeBotAuth struct {
	value string
	user  *tg.User
	err   error
}

func (f *fakeBotAuth) Bot(_ context.Context, token string) (*tg.AuthAuthorization, error) {
	f.value = token
	return &tg.AuthAuthorization{User: f.user}, f.err
}

func TestMTProtoBotIdentity(t *testing.T) {
	for _, token := range []string{"", "1234", "0:abcdefghijklmabcdefghijklmnop", "123456789:abc", "abc:abcdef0123456789abcdef", "123:abc\ndef456789abcdef0123"} {
		if _, ok := botTokenID(token); ok {
			t.Fatal("malformed token")
		}
	}
	f := &fakeBotAuth{user: &tg.User{ID: 123456789, Bot: true, FirstName: "Example", Username: "DemoBot"}}
	u, err := authorizeBot(t.Context(), f, testBotToken)
	if err != nil || u != f.user || f.value != testBotToken {
		t.Fatal("bot auth failed", err)
	}
	for _, user := range []*tg.User{{ID: 123456789}, {ID: 444, Bot: true}, nil} {
		f.user = user
		if _, err = authorizeBot(t.Context(), f, testBotToken); !errors.Is(err, ErrBotToken) {
			t.Fatal("accepted wrong identity", err)
		}
	}
	for _, e := range []error{tgerr.New(400, "ACCESS_TOKEN_INVALID"), tgerr.New(400, "ACCESS_TOKEN_EXPIRED"), errors.New(testBotToken)} {
		msg := loginFailure(e, true)
		if strings.Contains(msg, testBotToken) || strings.Contains(msg, "2FA") || msg == "" {
			t.Fatal("unsafe bot error")
		}
	}
}

type botRPC struct {
	configDC, checks int
	channelID        int64
	err              error
}

func (c *botRPC) HelpGetConfig(context.Context) (*tg.Config, error) {
	c.checks++
	return &tg.Config{ThisDC: c.configDC}, c.err
}
func (c *botRPC) ChannelsGetFullChannel(ctx context.Context, in tg.InputChannelClass) (*tg.MessagesChatFull, error) {
	c.checks++
	p := in.(*tg.InputChannel)
	if p.AccessHash != 0 || p.ChannelID != c.channelID {
		return nil, errors.New("unexpected peer")
	}
	ch := &tg.Channel{ID: c.channelID, Broadcast: true, AccessHash: 771, Title: "Storage", AdminRights: tg.ChatAdminRights{PostMessages: true, DeleteMessages: true}}
	return &tg.MessagesChatFull{FullChat: &tg.ChannelFull{ID: c.channelID}, Chats: []tg.ChatClass{ch}}, c.err
}

func (c *botRPC) ChannelsGetChannels(context.Context, []tg.InputChannelClass) (tg.MessagesChatsClass, error) {
	return nil, c.err
}
func (c *botRPC) ChannelsGetParticipant(context.Context, *tg.ChannelsGetParticipantRequest) (*tg.ChannelsChannelParticipant, error) {
	return nil, errors.New("unexpected participant lookup")
}
func TestBotConnectionAndChannel(t *testing.T) {
	rpc := &botRPC{configDC: 4, channelID: 70}
	channels, _, err := botStorage(t.Context(), rpc, 10, 0, nil)
	if err != nil || len(channels) != 0 || rpc.checks != 0 {
		t.Fatal("no storage required for login")
	}
	info, err := botDC(t.Context(), rpc)
	if err != nil || info.Current != 4 || info.Nearest != 0 || info.Country != "" || info.CheckedAt == "" || rpc.checks != 1 {
		t.Fatal(info, err)
	}
	channels, _, err = botStorage(t.Context(), rpc, 10, 70, nil)
	if err != nil || channels[70] == nil || channels[70].AccessHash != 771 || !eligible(channels[70]) {
		t.Fatal(err, channels)
	}
	rpc.err = tgerr.New(400, "CHANNEL_PRIVATE")
	if ch, _, err := botStorage(t.Context(), rpc, 10, 70, nil); err != nil || len(ch) > 0 {
		t.Fatal("inaccessible channel", err)
	}
	rpc.err = errors.New("offline")
	if _, err = botDC(t.Context(), rpc); err == nil {
		t.Fatal("returned invalid DC")
	}
	if _, _, err = botStorage(t.Context(), rpc, 10, 70, nil); err == nil {
		t.Fatal("failed check hidden")
	}
}

func TestBotCannotBeSelectedForMessageHistory(t *testing.T) {
	m := NewManager(t.Context(), config.Config{}, nil)
	defer m.Close()
	r := &route{manager: m, settings: accounts.Routing{Storage: 99, Roles: map[int64]accounts.Permissions{}}}
	for _, id := range []int64{1, 2} {
		m.users[id] = &connection{account: accounts.Account{ID: id, Bot: id == 1}, state: "online", store: &Store{}, channels: map[int64]*tg.Channel{99: {ID: 99, Broadcast: true}}}
		r.settings.Roles[id] = accounts.Permissions{Download: true}
	}
	for range 20 {
		ctx, err := r.Begin(t.Context(), backup.ReindexJob)
		if err != nil || ctx.Value(pinKey{}).(pinned).user.account.Bot {
			t.Fatal("bot used for history", err)
		}
		if _, err = r.resolve(ctx, backup.DownloadJob); err != nil {
			t.Fatal(err)
		}
	}
	m.users[2].wait = time.Now().Add(time.Minute)
	if _, err := r.Begin(t.Context(), backup.ReindexJob); !errors.Is(err, ErrUserHistory) {
		t.Fatal(err)
	}
	if _, err := r.Begin(t.Context(), backup.DownloadJob); err != nil {
		t.Fatal(err)
	}
}
func TestInvalidBotLoginDoesNotStartClient(t *testing.T) {
	m := NewManager(t.Context(), config.Config{}, nil)
	defer m.Close()
	status, err := m.LoginBot("bad")
	if !errors.Is(err, ErrBotToken) || m.SigningIn() {
		t.Fatal("started with bad token")
	}
	raw, _ := json.Marshal(status)
	if strings.Contains(string(raw), "bad") {
		t.Fatal("secret leaked")
	}
	m.users[42] = &connection{account: accounts.Account{ID: 42, UserID: 123456789, Bot: true}, state: "online"}
	if _, err = m.LoginBot(testBotToken); !errors.Is(err, ErrDuplicate) || m.SigningIn() {
		t.Fatal("existing bot should be rejected before opening a new session")
	}
}
