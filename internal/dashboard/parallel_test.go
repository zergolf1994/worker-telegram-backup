package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"worker-telegram-backup/internal/backup"
)

// Block the first two reads until the third finishes. When a slot opens,
// the short final part must be allowed to finish before either blocked part.
type gatedParts struct {
	backup.Local
	entered      chan string
	resume       chan struct{}
	wave         chan struct{}
	active, peak atomic.Int32
}

func (s *gatedParts) Get(ctx context.Context, channel, key string, id int64, dst io.Writer) error {
	n := s.active.Add(1)
	defer s.active.Add(-1)
	for prev := s.peak.Load(); prev < n; prev = s.peak.Load() {
		if s.peak.CompareAndSwap(prev, n) {
			break
		}
	}
	s.entered <- key[len(key)-5:]
	if s.wave != nil && strings.HasSuffix(key, ".00003") {
		select {
		case <-s.wave:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if strings.HasSuffix(key, ".00001") || strings.HasSuffix(key, ".00002") {
		select {
		case <-s.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.Local.Get(ctx, channel, key, id, dst)
}

func TestConcurrentRestoreOutOfOrder(t *testing.T) {
	root := t.TempDir()
	store := &gatedParts{Local: backup.Local{Root: filepath.Join(root, "objects")}, entered: make(chan string, 4), resume: make(chan struct{})}
	store.wave = make(chan struct{})
	svc, err := backup.Open(filepath.Join(root, "index"), store, 4)
	if err != nil {
		t.Fatal(err)
	}
	const original = "AAAAbbbbCCCCd"
	f, err := svc.Upload(t.Context(), "source", "sample.mkv", int64(len(original)), strings.NewReader(original))
	if err != nil {
		t.Fatal(err)
	}
	ui := New(svc, "local", 4, root, 3)
	defer ui.Close()
	path := "/api/files/" + f.ID
	ready := make(chan struct{})
	var body string
	go func() {
		defer close(ready)
		res := request(ui, "POST", path+"/prepare?progress=1", nil)
		body = res.Body.String()
	}()
	seen := map[string]bool{}
	deadline := time.After(2 * time.Second)
	for len(seen) < 4 {
		select {
		case part := <-store.entered:
			seen[part] = true
			if len(seen) == 3 {
				close(store.wave)
			}
		case <-deadline:
			if len(seen) < 3 {
				close(store.wave)
			}
			close(store.resume)
			<-ready
			t.Fatalf("parts did not run concurrently, started %v", seen)
		}
	}
	if res := request(ui, "DELETE", path, nil); res.Code != 409 {
		t.Errorf("delete while reading: %d", res.Code)
	}
	close(store.resume)
	<-ready
	if store.peak.Load() != 3 {
		t.Fatalf("peak active parts %d", store.peak.Load())
	}
	dec := json.NewDecoder(strings.NewReader(body))
	var url string
	counts := map[int]int64{}
	var last int64
	for dec.More() {
		var ev struct {
			URL, Error  string
			Done, Total int64
			Part        *struct {
				Number                      int
				Done, Total, BytesPerSecond int64
			}
		}
		if err := dec.Decode(&ev); err != nil {
			t.Fatal(err)
		}
		if ev.URL != "" {
			url = ev.URL
			continue
		}
		if ev.Error != "" || ev.Done < last || ev.Done > 13 || ev.Total != 13 {
			t.Fatal(body)
		}
		last = ev.Done
		if p := ev.Part; p != nil {
			if p.Done < counts[p.Number] || p.Done > p.Total || (p.Done > 0 && p.BytesPerSecond <= 0) {
				t.Fatalf("bad part metrics %+v", p)
			}
			counts[p.Number] = p.Done
		}
	}
	if fmt.Sprint(counts) != "map[1:4 2:4 3:4 4:1]" || last != 13 || url == "" {
		t.Fatal(body)
	}
	if r := request(ui, "GET", url, nil); r.Code != 200 || r.Body.String() != original {
		t.Fatalf("restore %d: %q", r.Code, r.Body.String())
	}
}

func TestCorruptPartStopsSiblingReads(t *testing.T) {
	root := t.TempDir()
	store := &gatedParts{Local: backup.Local{Root: filepath.Join(root, "objects")}, entered: make(chan string, 3), resume: make(chan struct{})}
	svc, err := backup.Open(filepath.Join(root, "index"), store, 4)
	if err != nil {
		t.Fatal(err)
	}
	f, err := svc.Upload(t.Context(), "source", "test.mkv", 10, strings.NewReader("0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "objects", "source", f.ID+".00003"), []byte("xx"), 0600); err != nil {
		t.Fatal(err)
	}
	ui := New(svc, "local", 4, root, 3)
	defer ui.Close()
	url := "/api/files/" + f.ID
	ready := make(chan struct{})
	var status int
	go func() { defer close(ready); status = request(ui, "POST", url+"/prepare", nil).Code }()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		close(store.resume)
		<-ready
		t.Fatal("damaged final part did not stop pending reads")
	}
	if status != 422 || store.active.Load() != 0 || len(ui.pending) != 0 {
		t.Fatal(status, store.active.Load(), len(ui.pending))
	}
	if paths, _ := filepath.Glob(filepath.Join(root, "restore-*")); len(paths) != 0 {
		t.Fatal(paths)
	}
	if r := request(ui, "DELETE", url, nil); r.Code != 204 {
		t.Fatal(r.Code)
	}
}
