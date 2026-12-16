package dashboard

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"worker-telegram-backup/internal/backup"
)

func setup(t *testing.T) (http.Handler, string) {
	t.Helper()
	root := t.TempDir()
	s, err := backup.Open(filepath.Join(root, "index"), backup.Local{Root: filepath.Join(root, "objects")}, 4)
	if err != nil {
		t.Fatal(err)
	}
	return New(s, "local", 4, root, 3), root
}

func request(h http.Handler, method, target string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:8896"+target, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestWebBackup(t *testing.T) {
	h, root := setup(t)
	original := []byte("ABCDE12345")
	name := "ตัวอย่าง.mkv"
	r := request(h, "POST", "/api/files?channel=processed&name="+url.QueryEscape(name), original)
	var f backup.File
	if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &f) != nil || len(f.Parts) != 3 || f.Name != name {
		t.Fatal(r.Code, r.Body.String())
	}
	if r = request(h, "GET", "/api/files", nil); r.Code != 200 || !strings.Contains(r.Body.String(), f.ID) {
		t.Fatal("missing file")
	}
	base := "/api/files/" + f.ID
	for _, tc := range []struct {
		part string
		want []byte
	}{{"2", original[4:8]}, {"0", original}} {
		r = request(h, "POST", base+"/prepare?part="+tc.part, nil)
		var result struct{ URL string }
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &result) != nil || result.URL == "" {
			t.Fatal(r.Code, r.Body.String())
		}
		r = request(h, "GET", result.URL, nil)
		if r.Code != 200 || !bytes.Equal(r.Body.Bytes(), tc.want) || !strings.Contains(r.Header().Get("Content-Disposition"), "attachment") {
			t.Fatal("bad restore", r.Code, r.Body.String())
		}
		if r = request(h, "GET", result.URL, nil); r.Code != 404 {
			t.Fatal("reused token")
		}
	}
	if r = request(h, "POST", base+"/prepare?part=4", nil); r.Code != 400 {
		t.Fatal("invalid part")
	}
	if err := os.WriteFile(filepath.Join(root, "objects", "processed", f.ID+".00001"), []byte("oops"), 0600); err != nil {
		t.Fatal(err)
	}
	if r = request(h, "POST", base+"/prepare", nil); r.Code != 422 {
		t.Fatal("did not reject corruption")
	}
	if paths, _ := filepath.Glob(filepath.Join(root, "restore-*")); len(paths) != 0 {
		t.Fatal("restore leak", paths)
	}
	if r = request(h, "DELETE", base, nil); r.Code != 204 {
		t.Fatal("delete", r.Body.String())
	}
	if r = request(h, "GET", "/api/files", nil); strings.Contains(r.Body.String(), f.ID) {
		t.Fatal("still listed")
	}
}

func TestBlockForeignRequests(t *testing.T) {
	h, _ := setup(t)
	for _, origin := range []string{"https://outside.test", "null", "http://127.0.0.1:4444"} {
		req := httptest.NewRequest("POST", "http://127.0.0.1:8896/api/files?channel=source&name=x", strings.NewReader("hello"))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/octet-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 403 {
			t.Fatal(origin, w.Code)
		}
	}
	req := httptest.NewRequest("GET", "http://evil.test/api/files", http.NoBody)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal("unexpected host allowed")
	}
	for _, path := range []string{"/", "/app.js", "/app.css", "/health"} {
		r := request(h, "GET", path, nil)
		data, _ := io.ReadAll(r.Body)
		if r.Code != 200 || len(data) == 0 {
			t.Fatal(path, r.Code)
		}
	}
}
