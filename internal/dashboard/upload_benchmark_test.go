package dashboard

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"worker-telegram-backup/internal/accounts"
	"worker-telegram-backup/internal/config"
)

func TestRoundComparison(t *testing.T) {
	data := []byte("same input for all four rounds")
	var calls []int
	var finals []int
	send := func(ctx context.Context, n int, size int64, r io.Reader, progress func(int64) error) error {
		b, e := io.ReadAll(r)
		if e != nil || !bytes.Equal(b, data) || int64(len(b)) != size {
			t.Fatal("input changed")
		}
		calls = append(calls, n)
		return progress(size)
	}
	err := compareUploads(t.Context(), bytes.NewReader(data), int64(len(data)), send, func(event speedEvent) error {
		if event.Stage == "done" {
			if event.BytesPerSecond <= 0 || event.Seconds <= 0 || event.Done != int64(len(data)) {
				t.Fatal(event)
			}
			finals = append(finals, event.Threads)
		}
		return nil
	})
	if err != nil || !slices.Equal(calls, []int{3, 8, 16, 24}) || !slices.Equal(finals, calls) {
		t.Fatal(err, calls, finals)
	}
	calls = nil
	err = compareUploads(t.Context(), bytes.NewReader(data), int64(len(data)), send, func(e speedEvent) error {
		if e.Stage == "done" {
			return context.Canceled
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || len(calls) != 1 {
		t.Fatal(err, calls)
	}
}
func TestSpeedSampleGuardsAndCleanup(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"", "1", "501", "99999999999", "abc"} {
		r := httptest.NewRequest("POST", "/?sampleMB="+n, nil)
		if _, _, err := speedSample(r, dir); err == nil {
			t.Fatal("accepted invalid size", n)
		}
	}
	r := httptest.NewRequest("POST", "/", strings.NewReader("short"))
	r.Header.Set("Content-Type", "application/octet-stream")
	r.ContentLength = 16000000
	if _, _, err := speedSample(r, dir); err == nil {
		t.Fatal("short file")
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 0 {
		t.Fatal("leaked temporary file")
	}
}
func TestWorkerSampleReuseAndCancel(t *testing.T) {
	dir := t.TempDir()
	req := httptest.NewRequest("POST", "/?sampleMB=25", nil)
	f, size, err := speedSample(req, dir)
	if err != nil || size != 25000000 {
		t.Fatal(size, err)
	}
	var a, b [32]byte
	if _, err = f.ReadAt(a[:], 42); err != nil {
		t.Fatal(err)
	}
	if _, err = f.ReadAt(b[:], 42); err != nil || a != b {
		t.Fatal("inconsistent sample", err)
	}
	discardSample(f)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	if _, _, err = speedSample(req.WithContext(ctx), dir); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if files, _ := os.ReadDir(dir); len(files) > 0 {
		t.Fatal("temporary file leak")
	}
}

func TestUploadControlSettingsAPI(t *testing.T) {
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
	post := func(s string) int {
		req := httptest.NewRequest("POST", "http://localhost/api/config", strings.NewReader(s))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}
	const body = `{"version":0,"apiId":123456,"apiHash":"0123456789abcdef0123456789abcdef","partSizeMB":500,"downloadThreads":3,"parallelParts":1,"maxThreads":9,"uploadThreads":8,"uploadConnections":16,"uploadParallelParts":2,"uploadMaxThreads":24}`
	for _, invalid := range []string{strings.Replace(body, "Threads\":8", "Threads\":0", 1), strings.Replace(body, "Parts\":2", "Parts\":9", 1), strings.Replace(body, "Connections\":16", "Connections\":42", 1)} {
		if code := post(invalid); code != 400 {
			t.Fatal(code)
		}
	}
	if code := post(body); code != 200 {
		t.Fatal(code)
	}
	read := request(h, "GET", "/api/config", nil)
	if !strings.Contains(read.Body.String(), `"uploadParallelParts":2`) || strings.Contains(read.Body.String(), "0123456789abcdef") {
		t.Fatal("invalid config response")
	}
	saved, err := db.WorkerConfig(cfg)
	if err != nil || saved.UploadThreads != 8 || saved.UploadMaxThreads != 24 || saved.UploadConnections != 16 {
		t.Fatal("settings not saved", err)
	}
	if code := post(body); code != 409 {
		t.Fatal(code)
	}
	if w := request(h, "POST", "/api/files/upload-benchmark?sampleMB=50", nil); w.Code != 503 {
		t.Fatal(w.Code)
	}
	h.uploadGate.Lock()
	defer h.uploadGate.Unlock()
	if w := request(h, "POST", "/api/files", nil); w.Code != 409 {
		t.Fatal(w.Code)
	}
}
