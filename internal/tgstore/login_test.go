package tgstore

import (
	"context"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"strings"
	"testing"
	"worker-telegram-backup/internal/config"
)

func TestChallengeAccess(t *testing.T) {
	m := NewManager(t.Context(), config.Config{}, nil)
	defer m.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &challenge{token: "private", cancel: cancel, password: make(chan string, 1)}
	m.login = c
	if err := c.show(ctx, qrlogin.NewToken([]byte("abc"), 1234)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LoginAction("poll", "other", ""); err == nil {
		t.Fatal("QR readable from another browser")
	}
	q, err := m.LoginAction("poll", "private", "")
	if err != nil || !strings.HasPrefix(q.Image, "iVBOR") {
		t.Fatal("invalid PNG")
	}
	if _, err = m.LoginAction("password", "private", "secret"); err == nil {
		t.Fatal("premature password")
	}
	if _, err = m.LoginAction("cancel", "private", ""); err != nil || ctx.Err() == nil {
		t.Fatal("login still active")
	}
	if _, err = m.LoginAction("poll", "private", ""); err == nil {
		t.Fatal("cancelled QR still accessible")
	}
}

func TestLoginBySavedPhone(t *testing.T) {
	m := NewManager(t.Context(), config.Config{}, nil)
	defer m.Close()
	if _, err := m.LoginAction("phone", "", ""); err == nil {
		t.Fatal("missing phone")
	}
	ch := &challenge{token: "private", password: make(chan string, 1), status: LoginStatus{State: "code"}}
	m.login = ch
	for _, tc := range [][2]string{{"password", "private"}, {"code", "wrong"}} {
		if _, err := m.LoginAction(tc[0], tc[1], "12345"); err == nil {
			t.Fatal("invalid login challenge accepted")
		}
	}
	res, err := m.LoginAction("code", "private", "12345")
	if err != nil || res.State != "waiting" || res.Image != "" || <-ch.password != "12345" {
		t.Fatal("auth code not forwarded", err)
	}
	if _, err = m.LoginAction("code", "private", "12345"); err == nil {
		t.Fatal("replayed code")
	}
}
