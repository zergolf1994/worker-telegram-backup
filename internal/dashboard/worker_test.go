package dashboard

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"worker-telegram-backup/internal/accounts"
	"worker-telegram-backup/internal/config"
)

func TestSetupGateAndLiveSettings(t *testing.T) {
	dir := t.TempDir()
	db, err := accounts.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.Config{Mode: "telegram", DataDir: dir, PartSize: 500000000, DownloadParallelParts: 1, DownloadMaxThreads: 9, DownloadThreads: 3}
	h, err := NewWorker(t.Context(), cfg, db)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	for _, path := range []string{"/api/files", "/api/accounts", "/api/accounts/login"} {
		method := "GET"
		if strings.HasSuffix(path, "login") {
			method = "POST"
		}
		if w := request(h, method, path, nil); w.Code != 428 {
			t.Fatal(path, w.Code)
		}
	}
	if w := request(h, "GET", "/api/config", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"ready":false`) {
		t.Fatal(w.Code, w.Body.String())
	}
	post := func(input, origin string) int {
		req := httptest.NewRequest("POST", "http://127.0.0.1:8896/api/config", strings.NewReader(input))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		for _, secret := range []string{"0123456789abcdef", "66876543210", "908766"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("secret in response")
			}
		}
		return w.Code
	}
	payload := func(version, part int, credentials string) string {
		return fmt.Sprintf(`{"version":%d,"partSizeMB":%d,"downloadThreads":2,"parallelParts":3,"maxThreads":7%s}`, version, part, credentials)
	}
	creds := `,"apiId":908766,"apiHash":"0123456789abcdef0123456789abcdef","phone":"+66876543210"`
	if post(payload(0, 10, creds), "https://example.org") != 403 || post(payload(0, 10, ""), "") != 400 {
		t.Fatal("setup bypass")
	}
	if post(payload(0, 1901, creds), "") != 400 || post(payload(0, 10, creds), "") != 200 {
		t.Fatal("validation")
	}
	if w := request(h, "GET", "/api/accounts", nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := request(h, "GET", "/api/config", nil); strings.Contains(w.Body.String(), "0123456789abcdef") || strings.Contains(w.Body.String(), "66876543210") || !strings.Contains(w.Body.String(), `"hasPhone":true`) {
		t.Fatal("read secrets or lost phone")
	}
	if post(payload(0, 55, ""), "") != 409 {
		t.Fatal("stale save")
	}
	if post(payload(1, 55, ""), "") != 200 {
		t.Fatal("update")
	}
	if w := request(h, "GET", "/api/files", nil); !strings.Contains(w.Body.String(), `"partSize":55000000`) || !strings.Contains(w.Body.String(), `"downloadLimit":7`) {
		t.Fatal(w.Body.String())
	}
	c, err := db.WorkerConfig(cfg)
	if err != nil || c.APIID != 908766 || c.Phone != "+66876543210" || c.PartSize != 55000000 || c.DownloadThreads != 2 || h.parallelParts != 3 {
		t.Fatal("lost live config", err)
	}
	if post(payload(2, 55, `,"clearPhone":true`), "") != 200 {
		t.Fatal("remove phone")
	}
	c, err = db.WorkerConfig(cfg)
	if err != nil || c.Phone != "" {
		t.Fatal("phone still set")
	}
}
