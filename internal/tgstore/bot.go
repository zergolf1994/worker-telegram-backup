package tgstore

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"time"

	"github.com/gotd/td/tg"

	"worker-telegram-backup/internal/backup"
)

var (
	ErrBotToken     = errors.New("ตรวจ Bot Token จาก @BotFather แล้วลองอีกครั้ง")
	ErrUserHistory  = errors.New("การสร้างดัชนีจากประวัติแชนแนลต้องใช้บัญชีผู้ใช้ที่พร้อมและเปิดสิทธิ์ดาวน์โหลด")
	botTokenPattern = regexp.MustCompile("^([1-9][0-9]{0,18}):[A-Za-z0-9_-]{16,256}$")
)

func botTokenID(token string) (int64, bool) {
	match := botTokenPattern.FindStringSubmatch(token)
	if match == nil {
		return 0, false
	}
	id, err := strconv.ParseInt(match[1], 10, 64)
	return id, err == nil
}

type botAuthenticator interface {
	Bot(context.Context, string) (*tg.AuthAuthorization, error)
}

// The token is used for auth.importBotAuthorization only. The session returned
// by gotd can be reopened independently of the original token.
func authorizeBot(ctx context.Context, auth botAuthenticator, token string) (*tg.User, error) {
	id, ok := botTokenID(token)
	if !ok {
		return nil, ErrBotToken
	}
	result, err := auth.Bot(ctx, token)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, ErrBotToken
	}
	u, ok := result.User.(*tg.User)
	if !ok || u == nil || !u.Bot || u.ID != id {
		return nil, ErrBotToken
	}
	return u, nil
}

type configReader interface {
	HelpGetConfig(context.Context) (*tg.Config, error)
}

// help.getNearestDc is restricted to users. A bot can read this_dc via
// help.getConfig but must not be shown a guessed nearest DC or country.
func botDC(ctx context.Context, api configReader) (backup.DCInfo, error) {
	start := time.Now()
	cfg, err := api.HelpGetConfig(ctx)
	if err != nil {
		return backup.DCInfo{}, err
	}
	if cfg == nil || cfg.ThisDC <= 0 {
		return backup.DCInfo{}, backup.ErrNoDC
	}
	return backup.DCInfo{Current: cfg.ThisDC, ElapsedMS: time.Since(start).Milliseconds(), CheckedAt: time.Now().UTC().Format(time.RFC3339)}, nil
}

func (m *Manager) AccountDC(ctx context.Context, id int64) (backup.DCInfo, error) {
	m.mu.Lock()
	u := m.users[id]
	if u == nil || u.store == nil || u.state != "online" {
		m.mu.Unlock()
		return backup.DCInfo{}, ErrOffline
	}
	if time.Now().Before(u.wait) {
		m.mu.Unlock()
		return backup.DCInfo{}, ErrWait
	}
	st, bot := u.store, u.account.Bot
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var info backup.DCInfo
	var err error
	if bot {
		info, err = botDC(ctx, st.client.API())
	} else {
		info, err = st.InspectDC(ctx)
	}
	if err != nil {
		return backup.DCInfo{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.users[id] != u || u.store != st {
		return backup.DCInfo{}, ErrOffline
	}
	u.dc = info.Current
	return info, nil
}
