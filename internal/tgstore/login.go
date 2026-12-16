package tgstore

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"rsc.io/qr"
	"worker-telegram-backup/internal/accounts"
)

type LoginStatus struct {
	AccountID int64  `json:"accountId,omitempty"`
	Token     string `json:"token,omitempty"`
	State     string `json:"state"`
	Image     string `json:"image,omitempty"`
	Error     string `json:"error,omitempty"`
}
type challenge struct {
	phone    bool
	mu       sync.Mutex
	token    string
	cancel   context.CancelFunc
	password chan string
	status   LoginStatus
}

var (
	ErrChallenge = errors.New("คำขอเข้าสู่ระบบไม่ถูกต้องหรือหมดเวลา")
	ErrLoginBusy = errors.New("มีการเข้าสู่ระบบอยู่แล้ว กรุณารอหรือยกเลิกก่อน")
	ErrDuplicate = errors.New("มีบัญชีนี้แล้ว กรุณาเลือกบัญชีอื่น")
	ErrSelected  = errors.New("เลือกบัญชีหลักใหม่และบันทึกก่อนนำบัญชีนี้ออก")
)

func (c *challenge) show(_ context.Context, t qrlogin.Token) error {
	code, err := qr.Encode(t.URL(), qr.M)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status = LoginStatus{State: "qr", Image: base64.StdEncoding.EncodeToString(code.PNG())}
	return nil
}
func (c *challenge) askPassword(ctx context.Context) (string, error) {
	return c.prompt(ctx, "password")
}
func (c *challenge) prompt(ctx context.Context, state string) (string, error) {
	c.mu.Lock()
	c.status = LoginStatus{State: state}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case p := <-c.password:
		return p, nil
	}
}

// Send a fixed explanation to the browser. Upstream messages may include credentials.
func loginFailure(err error, bot bool) string {
	switch {
	case tgerr.Is(err, "API_ID_INVALID", "API_ID_PUBLISHED_FLOOD"):
		return "Telegram ไม่ยอมรับข้อมูลแอป ตรวจ API ID และ API Hash ในหน้าตั้งค่า Worker"
	case tgerr.Is(err, "PHONE_NUMBER_INVALID"):
		return "Telegram ไม่ยอมรับเบอร์นี้ กรุณาตรวจเบอร์ที่บันทึกไว้"
	case errors.Is(err, ErrDuplicate):
		return ErrDuplicate.Error()
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return ErrChallenge.Error()
	case errors.Is(err, ErrBotToken), tgerr.Is(err, "ACCESS_TOKEN_INVALID", "ACCESS_TOKEN_EXPIRED", "BOT_TOKEN_INVALID", "TOKEN_INVALID"):
		return ErrBotToken.Error()
	}
	if wait, ok := tgerr.AsFloodWait(err); ok {
		return fmt.Sprintf("Telegram ขอให้รอ %d วินาที", int(wait.Seconds())+1)
	}
	if bot {
		return "เชื่อมต่อ Bot ไม่สำเร็จ ตรวจสอบ Bot Token และการเชื่อมต่อ Telegram"
	}
	return "เข้าสู่ระบบไม่สำเร็จ ตรวจรหัสยืนยันหรือรหัสผ่าน 2FA แล้วลองอีกครั้ง"
}

func (m *Manager) LoginBot(botToken string) (LoginStatus, error) {
	return m.loginAction("bot", "", "", strings.TrimSpace(botToken))
}

// Only the browser which started a challenge receives its random handle.
// Never include the QR or the password in a GET, a URL or the account list.
func (m *Manager) LoginAction(action, token, password string) (LoginStatus, error) {
	if action == "bot" {
		return LoginStatus{}, ErrChallenge
	}
	return m.loginAction(action, token, password, "")
}

func (m *Manager) loginAction(action, token, password, botToken string) (LoginStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.login
	if action == "bot" {
		id, ok := botTokenID(botToken)
		if !ok {
			return LoginStatus{}, ErrBotToken
		}
		for _, u := range m.users {
			if u.account.UserID == id && u.state != "expired" {
				return LoginStatus{}, ErrDuplicate
			}
		}
	}
	if action == "start" || action == "phone" || action == "bot" {
		if m.cfg.APIID == 0 || m.cfg.APIHash == "" || (action == "phone" && m.cfg.Phone == "") {
			return LoginStatus{}, ErrChallenge
		}
		if c != nil {
			c.mu.Lock()
			state := c.status.State
			c.mu.Unlock()
			if state != "done" && state != "error" {
				return LoginStatus{}, ErrLoginBusy
			}
		}
		ctx, cancel := context.WithTimeout(m.ctx, 3*time.Minute)
		var b [24]byte
		rand.Read(b[:])
		c = &challenge{token: hex.EncodeToString(b[:]), cancel: cancel, password: make(chan string, 1), status: LoginStatus{State: "waiting"}}
		c.phone = action == "phone"
		m.login = c
		m.wg.Go(func() {
			defer cancel()
			a, err := m.authenticate(ctx, c, botToken)
			status := LoginStatus{State: "done", AccountID: a.ID}
			if err != nil {
				if ctx.Err() != nil {
					err = ctx.Err()
				}
				status = LoginStatus{State: "error", Error: loginFailure(err, botToken != "")}
			}
			c.mu.Lock()
			c.status = status
			c.mu.Unlock()
		})
		return LoginStatus{Token: c.token, State: "waiting"}, nil
	}
	if c == nil || token == "" || token != c.token {
		return LoginStatus{}, ErrChallenge
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch action {
	case "poll":
	case "cancel":
		c.cancel()
		m.login = nil
		c.status = LoginStatus{State: "cancelled"}
	case "password", "code":
		if c.status.State != action || password == "" {
			return LoginStatus{}, ErrChallenge
		}
		c.status = LoginStatus{State: "waiting"}
		c.password <- password
	default:
		return LoginStatus{}, ErrChallenge
	}
	return c.status, nil
}

type webAuth struct {
	auth.UserAuthenticator
	c *challenge
}

func (w webAuth) Password(ctx context.Context) (string, error) { return w.c.askPassword(ctx) }
func (m *Manager) TerminalLogin(ctx context.Context) error {
	a, err := m.authenticate(ctx, nil, "")
	if err != nil {
		return err
	}
	fmt.Printf("Signed in as %s. Choose accounts and channels in the dashboard.\n", a.Name)
	return nil
}

// Authorize in temporary memory. Stop the login client before opening the
// resulting session as a long-lived worker, so the same key is never run twice.
func (m *Manager) authenticate(ctx context.Context, c *challenge, botToken string) (accounts.Account, error) {
	var a accounts.Account
	users, err := m.db.List()
	if err != nil {
		return a, err
	}
	storage := &session.StorageMemory{}
	d := tg.NewUpdateDispatcher()
	signal := qrlogin.OnLoginToken(d)
	opts := telegram.Options{SessionStorage: storage, UpdateHandler: d}
	if botToken != "" {
		opts = telegram.Options{SessionStorage: storage, NoUpdates: true}
	}
	cli := telegram.NewClient(m.cfg.APIID, m.cfg.APIHash, opts)
	err = cli.Run(ctx, func(ctx context.Context) error {
		if botToken != "" {
			user, err := authorizeBot(ctx, cli.Auth(), botToken)
			if err != nil {
				return err
			}
			a.UserID, a.Name, a.Bot = user.ID, displayName(user), true
			return nil
		}
		if c == nil {
			if err := authorize(ctx, cli, m.cfg.Phone); err != nil {
				return err
			}
		} else if c.phone {
			code := auth.CodeAuthenticatorFunc(func(ctx context.Context, _ *tg.AuthSentCode) (string, error) { return c.prompt(ctx, "code") })
			flow := auth.NewFlow(webAuth{auth.Constant(m.cfg.Phone, "", code), c}, auth.SendCodeOptions{})
			if err := flow.Run(ctx, cli.Auth()); err != nil {
				return err
			}
		} else {
			var except []int64
			m.mu.Lock()
			for _, u := range m.users {
				if u.account.UserID > 0 && u.state == "online" {
					except = append(except, u.account.UserID)
				}
			}
			m.mu.Unlock()
			q := qrlogin.NewQR(cli.API(), m.cfg.APIID, m.cfg.APIHash, qrlogin.Options{Migrate: cli.MigrateTo, Password: c.askPassword})
			if _, err := q.Auth(ctx, signal, c.show, except...); err != nil {
				return err
			}
		}
		user, err := cli.Self(ctx)
		if err != nil {
			return err
		}
		a.UserID = user.ID
		a.Name = displayName(user)
		return nil
	})
	if err != nil {
		return a, err
	}
	data, err := storage.Bytes(nil)
	if err != nil {
		return a, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err = ctx.Err(); err != nil {
		return a, err
	}
	for _, old := range users {
		if old.UserID == a.UserID {
			// Renew an expired session in place without changing its route.
			u := m.users[old.ID]
			if u == nil || u.state != "expired" || old.Bot != a.Bot {
				return a, ErrDuplicate
			}
			a.ID = old.ID
		}
	}
	if a.ID == 0 {
		a.ID, err = m.db.AddAccount(a, data)
	} else {
		err = m.db.Session(a.ID).StoreSession(ctx, data)
	}
	if err == nil && c != nil {
		m.connect(a)
	}
	return a, err
}
func (m *Manager) Forget(id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u := m.users[id]
	if u == nil {
		return ErrOffline
	}
	if id == m.selected.Main {
		return ErrSelected
	}
	if err := m.db.Forget(id); err != nil {
		return err
	}
	if u.cancel != nil {
		u.cancel()
	}
	delete(m.users, id)
	m.selected.Roles = maps.Clone(m.selected.Roles)
	delete(m.selected.Roles, id)
	return nil
}
