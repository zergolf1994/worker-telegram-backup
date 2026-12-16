package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"worker-telegram-backup/internal/backup"
)

type remoteTransport func(*http.Request) (*http.Response, error)

func (f remoteTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func remoteServer(t *testing.T, transport remoteTransport) *Server {
	t.Helper()
	h, _ := setup(t)
	d := h.(*Server)
	t.Cleanup(d.Close)
	client := newRemoteClient()
	client.Transport = transport
	d.remote = client
	return d
}
func remotePost(d *Server, payload string, progress bool) *httptest.ResponseRecorder {
	target := "http://127.0.0.1:8896/api/files/remote"
	if progress {
		target += "?progress=1"
	}
	req := httptest.NewRequest("POST", target, strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, req)
	return w
}
func remoteResponse(req *http.Request, data string, size int64) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "video/mp4")
	return &http.Response{Request: req, StatusCode: 200, Header: h, ContentLength: size, Body: io.NopCloser(strings.NewReader(data))}
}

const remotePayload = `{"url":"http://93.184.216.34:8888/example.mp4?token=never-store","channel":"processed"}`

func TestRemoteStreamsMultipartAndRestores(t *testing.T) {
	const data = "example-video-data"
	calls := 0
	d := remoteServer(t, func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Port() != "8888" || req.Method != "GET" || req.Header.Get("Cookie") != "" || req.Header.Get("Authorization") != "" {
			t.Fatal("request changed")
		}
		return remoteResponse(req, data, int64(len(data))), nil
	})
	w := remotePost(d, remotePayload, false)
	var f backup.File
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &f) != nil || f.Name != "example.mp4" || f.Channel != "processed" || f.State != "ready" || len(f.Parts) != 5 || calls != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	var buf bytes.Buffer
	if err := d.service.Restore(t.Context(), f.ID, 0, &buf); err != nil || buf.String() != data {
		t.Fatal(err, buf.String())
	}
	if strings.Contains(w.Body.String(), "never-store") || strings.Contains(request(d, "GET", "/api/files", nil).Body.String(), "never-store") {
		t.Fatal("source secret stored")
	}
}

func TestRemoteUnknownLengthAndProgress(t *testing.T) {
	d := remoteServer(t, func(req *http.Request) (*http.Response, error) {
		res := remoteResponse(req, "123456789", -1)
		res.Header.Set("Content-Disposition", "attachment; filename*=UTF-8''clip%20one.mkv")
		return res, nil
	})
	w := remotePost(d, `{"url":"https://example.org/download","channel":"source","partSizeMB":1}`, true)
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "ndjson") {
		t.Fatal(w.Code, w.Body.String())
	}
	dec := json.NewDecoder(w.Body)
	stages := map[string]bool{}
	var file backup.File
	for dec.More() {
		var evt struct {
			Stage string
			File  *backup.File
			Error string
		}
		if err := dec.Decode(&evt); err != nil || evt.Error != "" {
			t.Fatal(err, evt.Error)
		}
		stages[evt.Stage] = true
		if evt.File != nil {
			file = *evt.File
		}
	}
	if !stages["fetching"] || !stages["uploading"] || !stages["done"] || file.Name != "clip one.mkv" || len(file.Parts) != 1 || file.Size != 9 {
		t.Fatal(stages, file)
	}
	if paths, _ := filepath.Glob(filepath.Join(d.staging, "remote-*")); len(paths) != 0 {
		t.Fatal("staging leaked")
	}
}

func TestRemoteRejectsUnsafeTargets(t *testing.T) {
	calls := 0
	d := remoteServer(t, func(r *http.Request) (*http.Response, error) {
		calls++
		res := remoteResponse(r, "", 0)
		res.StatusCode = http.StatusFound
		res.Header.Set("Location", "http://169.254.169.254/latest/meta-data/")
		return res, nil
	})
	for _, s := range []string{"", "no url", "ftp://example.org/file", "file:///C:/demo", "http://user:pass@example.org/file", "http://localhost:8896/api/config", "http://127.0.0.1", "http://[::1]/", "http://10.1.2.3", "https://[::ffff:192.168.1.1]/x", "http://100.64.1.2/", "http://169.254.169.254/", "https://[fe80::1%25eth0]/"} {
		body, _ := json.Marshal(map[string]string{"url": s, "channel": "source"})
		if w := remotePost(d, string(body), false); w.Code != 400 {
			t.Fatal(s, w.Code, w.Body.String())
		}
	}
	for _, s := range []string{`{"channel":"invalid","url":"https://example.com/a"}`, `{"channel":"source","url":"https://example.com/a","partSizeMB":1901}`, `{"channel":"source","url":"https://example.com/a","partSizeMB":0}`, remotePayload + "{}"} {
		if w := remotePost(d, s, false); w.Code != 400 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if calls != 0 {
		t.Fatal("contacted blocked destination")
	}
	if w := remotePost(d, remotePayload, false); w.Code < 400 || calls != 1 || strings.Contains(w.Body.String(), "never-store") {
		t.Fatal("redirect allowed", calls, w.Code, w.Body.String())
	}
	if w := request(d, "POST", "/api/files/remote", []byte(remotePayload)); w.Code != 415 {
		t.Fatal("unexpected content-type", w.Code)
	}
	req := httptest.NewRequest("POST", "http://localhost/api/files/remote", strings.NewReader(remotePayload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://outside.test")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, req)
	if w.Code != 403 || calls != 1 {
		t.Fatal("cross origin", w.Code)
	}
}
func TestRemoteBadSourceRollsBack(t *testing.T) {
	for _, tc := range []struct {
		label     string
		code      int
		size      int64
		body, typ string
	}{
		{"not found", 404, 3, "bad", "text/plain"},
		{"partial", 206, 3, "abc", "video/mp4"},
		{"login page", 200, 4, "oops", "text/html; charset=utf-8"},
		{"empty", 200, 0, "", "video/mp4"},
		{"too many parts", 200, 40001, "", "video/mp4"},
		{"truncated", 200, 10, "abcdef", "video/mp4"},
		{"empty chunked", 200, -1, "", "video/mp4"},
		{"oversize chunked", 200, -1, strings.Repeat("a", 40001), "video/mp4"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			d := remoteServer(t, func(req *http.Request) (*http.Response, error) {
				res := remoteResponse(req, tc.body, tc.size)
				res.StatusCode = tc.code
				res.Header.Set("Content-Type", tc.typ)
				return res, nil
			})
			w := remotePost(d, remotePayload, false)
			if w.Code < 400 || len(d.service.List()) != 0 || strings.Contains(w.Body.String(), "never-store") {
				t.Fatal(w.Code, w.Body.String())
			}
			if paths, _ := filepath.Glob(filepath.Join(d.staging, "objects", "processed", "*")); len(paths) > 0 {
				t.Fatal("partial file left", paths)
			}
			if paths, _ := filepath.Glob(filepath.Join(d.staging, "remote-*")); len(paths) > 0 {
				t.Fatal("temporary file left", paths)
			}
		})
	}
}
func TestRemoteCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := remoteServer(t, func(req *http.Request) (*http.Response, error) {
		cancel()
		return nil, req.Context().Err()
	})
	req := httptest.NewRequestWithContext(ctx, "POST", "http://localhost/api/files/remote", strings.NewReader(remotePayload))
	req.Header.Set("Content-Type", "application/json")
	d.ServeHTTP(httptest.NewRecorder(), req)
	if len(d.service.List()) != 0 {
		t.Fatal("cancelled request was saved")
	}
}
func TestRemoteURLNeverSentToPrivateAddress(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "0.0.0.0", "192.168.0.1", "::ffff:10.0.0.1", "fd00::1", "::1", "100.64.0.1", "169.254.169.254", "224.0.0.1", "192.0.2.3", "64:ff9b::a00:1", "2002:7f00:1::1"} {
		if publicAddress(s) {
			t.Error("allowed", s)
		}
	}
	for _, s := range []string{"93.184.216.34", "2606:4700:4700::1111"} {
		if !publicAddress(s) {
			t.Error("blocked public", s)
		}
	}
	for _, s := range []string{"127.0.0.1:8888", "[::ffff:10.11.12.13]:80", "[::1]:443", "not-an-ip:443"} {
		if checkSocket(t.Context(), "tcp", s, nil) == nil {
			t.Errorf("permitted a private dial %s", s)
		}
	}
}

func TestRemotePublicRedirectAndSecretHandling(t *testing.T) {
	calls := 0
	d := remoteServer(t, func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			res := remoteResponse(req, "", 0)
			res.StatusCode = 302
			res.Header.Set("Location", "https://cdn.example.org/stream?ticket=secret")
			return res, nil
		}
		if req.Header.Get("Referer") != "" {
			t.Fatal("source URL sent to redirect target")
		}
		return remoteResponse(req, "abc", 3), nil
	})
	w := remotePost(d, remotePayload, true)
	if w.Code != 200 || calls != 2 || !strings.Contains(w.Body.String(), `"stage":"done"`) || !strings.Contains(w.Body.String(), "example.mp4") || strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "never-store") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestRemoteProgressErrorClearsParts(t *testing.T) {
	d := remoteServer(t, func(req *http.Request) (*http.Response, error) { return remoteResponse(req, "abcde", 12), nil })
	w := remotePost(d, remotePayload, true)
	if !strings.Contains(w.Body.String(), `"stage":"error"`) || strings.Contains(w.Body.String(), `"stage":"done"`) || len(d.service.List()) != 0 {
		t.Fatal(w.Body.String())
	}
	if parts, _ := filepath.Glob(filepath.Join(d.staging, "objects", "processed", "*")); len(parts) > 0 {
		t.Fatal("incomplete upload remained", parts)
	}
}
