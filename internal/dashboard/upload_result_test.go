package dashboard

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBrowserCanRecoverUploadResult(t *testing.T) {
	d, st, _ := testTargetServer(t)
	const endpoint = "/api/files/upload-result"
	const path = "/api/files?channel=source&name=private.mp4&uploadDC=4&partSizeMB=500"
	do := func(method, url, id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:8896"+url, bytes.NewReader([]byte("testdata")))
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("X-Upload-ID", id)
		w := httptest.NewRecorder()
		d.ServeHTTP(w, req)
		return w
	}
	id := strings.Repeat("a", 32)
	other := strings.Repeat("b", 32)
	st.reject = true
	if w := do("POST", path, id); w.Code != 502 {
		t.Fatal(w.Code)
	}
	if w := do("GET", endpoint, id); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"error"`) || !strings.Contains(w.Body.String(), `"error":`) || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "unavailable DC") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := do("GET", endpoint, other); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := do("POST", path, id); w.Code != 502 || st.opened.Load() != 1 {
		t.Fatal("duplicate request retried Telegram", w.Code)
	}
	st.reject = false
	if w := do("POST", path, other); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := do("GET", endpoint, other); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"done"`) || strings.Contains(w.Body.String(), "private") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := do("POST", path, other); w.Code != 201 || st.opened.Load() != 2 || len(d.service.List()) != 1 {
		t.Fatal("duplicate backup", w.Code)
	}
	if w := do("POST", path, "bad"); w.Code != 400 {
		t.Fatal(w.Code)
	}
}

func TestUploadResultsAreScopedAndExpire(t *testing.T) {
	var results uploadResults
	now := time.Now()
	key := uploadKey{route: "storage-one", id: strings.Repeat("a", 32)}
	if _, found := results.start(key, now); found {
		t.Fatal("already running")
	}
	if s, found := results.start(key, now); !found || s.State != "pending" {
		t.Fatal(s)
	}
	results.finish(key, uploadResult{State: "error", Error: "DC4"}, now)
	if _, ok := results.find(uploadKey{route: "storage-two", id: key.id}, now); ok {
		t.Fatal("wrong storage")
	}
	if _, ok := results.find(key, now.Add(6*time.Minute)); ok {
		t.Fatal("expired outcome")
	}
}
