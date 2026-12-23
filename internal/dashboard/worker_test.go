package dashboard

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"worker-telegram-backup/internal/accounts"
	"worker-telegram-backup/internal/config"
)

func TestPublicDashboard(t *testing.T) {
	for _, public := range []bool{false, true} {
		address := "127.0.0.1:8896"
		if public {
			address = "0.0.0.0:8896"
		}
		h, err := NewWorker(t.Context(), config.Config{Mode: "local", Address: address, DataDir: t.TempDir(), PartSize: 500000000}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		check := func(method, host, path, origin string, want int) string {
			t.Helper()
			r := httptest.NewRequest(method, "http://"+host+":8896"+path, strings.NewReader("testdata"))
			r.Header.Set("Content-Type", "application/octet-stream")
			if origin != "" {
				r.Header.Set("Origin", origin)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("public=%v %s %s %s got %d, want %d", public, host, method, path, w.Code, want)
			}
			return w.Body.String()
		}
		const ip = "203.0.113.20"
		want := 403
		if public {
			want = 200
		}
		for _, path := range []string{"/", "/api/config", "/api/files", "/health"} {
			check("GET", ip, path, "", want)
			check("GET", "worker.example", path, "", want)
			check("GET", "127.0.0.1", path, "", 200)
		}
		if body := check("GET", "localhost", "/health", "", 200); !strings.Contains(body, fmt.Sprintf(`"public":%t`, public)) {
			t.Fatal("incorrect public flag", body)
		}
		if public {
			path := "/api/files?channel=source&name=test.mp4"
			check("POST", ip, path, "https://other.example", 403)
			check("POST", ip, path, "http://"+ip+":8896", 201)
		}
	}
}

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
	manager := h.accounts
	if post(payload(3, 55, `,"uploadDC":5,"uploadMediaOnly":true`), "") != 400 ||
		post(payload(3, 55, `,"uploadDC":4,"uploadMediaOnly":true`), "") != 200 {
		t.Fatal("DC4 settings")
	}
	if h.accounts != manager {
		t.Fatal("changing only DC should not reconnect accounts")
	}
	for _, path := range []string{"/api/config", "/api/files"} {
		body := request(h, "GET", path, nil).Body.String()
		if !strings.Contains(body, `"uploadDC":4`) || !strings.Contains(body, `"uploadMediaOnly":true`) {
			t.Fatal(path, body)
		}
	}
	if post(payload(4, 55, ""), "") != 200 {
		t.Fatal("older API settings")
	}
	c, err = db.WorkerConfig(cfg)
	if err != nil || c.UploadDC != 4 || !c.UploadMediaOnly || c.APIID != 908766 {
		t.Fatal("lost upload settings", err)
	}
	if post(payload(5, 55, `,"uploadDC":0,"uploadMediaOnly":false`), "") != 200 || h.uploadTarget.DC != 0 || h.uploadTarget.MediaOnly {
		t.Fatal("switch to auto")
	}
	for _, bad := range []string{"http://169.254.169.254/scraper", "file:///a", "https://user:secret@example.org", "https://example.org/?token=x"} {
		if post(payload(6, 55, fmt.Sprintf(`,"urlScraping":%q`, bad)), "") != 400 {
			t.Fatal("allowed invalid scraper")
		}
	}
	if post(payload(6, 55, `,"urlScraping":" http://scrape.example:8081/ "`), "") != 200 || post(payload(7, 55, ""), "") != 200 {
		t.Fatal("scraper settings")
	}
	c, err = db.WorkerConfig(cfg)
	if err != nil || c.URLScraping != "http://scrape.example:8081/scraper" || !strings.Contains(request(h, "GET", "/api/config", nil).Body.String(), c.URLScraping) {
		t.Fatal("scraper did not persist", err)
	}
	if post(payload(8, 55, `,"urlScraping":"http://127.0.0.1:8081/scraper"`), "") != 200 {
		t.Fatal("local scraper settings refused")
	}
	c, err = db.WorkerConfig(cfg)
	if err != nil || c.URLScraping != "http://127.0.0.1:8081/scraper" || h.scraperURL != c.URLScraping {
		t.Fatal("local scraper setting not applied", err)
	}
	if post(payload(9, 55, `,"urlScraping":""`), "") != 200 || h.scraperURL != "" {
		t.Fatal("disable scraper")
	}
	if h.accounts != manager {
		t.Fatal("switched account manager")
	}
}
