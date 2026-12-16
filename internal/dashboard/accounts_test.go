package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"
	"worker-telegram-backup/internal/accounts"
	"worker-telegram-backup/internal/config"
	"worker-telegram-backup/internal/tgstore"
)

func TestAccountManagement(t *testing.T) {
	dir := t.TempDir()
	db, err := accounts.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := tgstore.NewManager(t.Context(), config.Config{DataDir: dir, PartSize: 512}, db)
	defer m.Close()
	s, err := m.Open(false)
	if err != nil {
		t.Fatal(err)
	}
	h := New(s, "telegram", 512, dir, 1, m)
	defer h.Close()
	if w := request(h, "GET", "/api/accounts", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"accounts":[]`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request(h, "POST", "/api/files?name=a&channel=source", []byte("abc")); w.Code != 503 || len(s.List()) != 0 {
		t.Fatal(w.Code)
	}
	if w := request(h, "POST", "/api/accounts/login", nil); w.Code != 415 {
		t.Fatal(w.Code)
	}
	post := func(path, body, origin string) int {
		req := httptest.NewRequest("POST", "http://127.0.0.1:8896/api/accounts/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), "fake-secret") {
			t.Fatal("bot credential leaked in response")
		}
		return w.Code
	}
	if code := post("settings", "{}", "https://example.com"); code != 403 {
		t.Fatal(code)
	}
	h.routes.RLock()
	if code := post("settings", "{}", ""); code != 409 {
		t.Fatal(code)
	}
	h.routes.RUnlock()
	if code := post("settings", `{"upload":33,"download":42,"source":4,"processed":4}`, ""); code != 400 {
		t.Fatal(code)
	}
	if code := post("settings", `{"storage":4,"main":12,"roles":{},"revision":1}`, ""); code != 400 {
		t.Fatal(code)
	}
	if code := post("check", `{"storage":4}`, ""); code != 200 {
		t.Fatal(code)
	}
	if code := post("check", `{"storage":4}`, "https://example.com"); code != 403 {
		t.Fatal(code)
	}
	if code := post("login", `{"action":"poll","token":"invalid"}`, ""); code != 400 {
		t.Fatal(code)
	}
	for _, body := range []string{
		`{"action":"bot","botToken":"fake-secret"}`,
		`{"action":"bot","token":"fake-secret"}`,
		`{"action":"poll","botToken":"fake-secret"}`,
		`{"action":"bot","botToken":"fake-secret","password":"anything"}`,
	} {
		if code := post("login", body, ""); code != 400 {
			t.Fatal(code)
		}
	}
	if code := post("dc", `{"id":123}`, ""); code != 503 {
		t.Fatal(code)
	}
	if code := post("dc", `{"id":123,"botToken":"fake-secret"}`, ""); code != 400 {
		t.Fatal(code)
	}
	if code := post("dc", `{"id":123}`, "https://example.com"); code != 403 {
		t.Fatal(code)
	}
	if code := post("settings", `{"password":"123"}`, ""); code != 400 {
		t.Fatal(code)
	}
}
