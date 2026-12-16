package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"worker-telegram-backup/internal/backup"
)

type restoreEvent struct {
	Done, Total int64
	URL, Error  string
}

func TestProgressReportsVerifiedRestore(t *testing.T) {
	h, root := setup(t)
	upload := request(h, "POST", "/api/files?channel=source&name=clip.mkv", []byte("abcdefghij"))
	var f backup.File
	if err := json.Unmarshal(upload.Body.Bytes(), &f); err != nil || upload.Code != 201 {
		t.Fatal(upload.Body.String())
	}
	path := "/api/files/" + f.ID + "/prepare?progress=1"
	for _, tc := range []struct{ part, want string }{
		{"0", "abcdefghij"}, {"2", "efgh"}, {"3", "ij"},
	} {
		res := request(h, "POST", path+"&part="+tc.part, nil)
		if !res.Flushed || !strings.HasPrefix(res.Header().Get("Content-Type"), "application/x-ndjson") {
			t.Fatalf("expected live updates, got %s", res.Body.String())
		}
		dec := json.NewDecoder(res.Body)
		var last, first int64 = -1, -1
		var url string
		for dec.More() {
			var event restoreEvent
			if err := dec.Decode(&event); err != nil {
				t.Fatal(err)
			}
			if event.Error != "" || url != "" {
				t.Fatalf("unexpected update %+v", event)
			}
			if event.URL != "" {
				url = event.URL
				continue
			}
			if first < 0 {
				first = event.Done
			}
			if event.Done < last || event.Total != int64(len(tc.want)) || event.Done > event.Total {
				t.Fatalf("bad byte counts %+v", event)
			}
			last = event.Done
		}
		if first != 0 || last != int64(len(tc.want)) || url == "" {
			t.Fatalf("incomplete progress %d..%d, url %q", first, last, url)
		}
		if got := request(h, "GET", url, nil); got.Code != 200 || got.Body.String() != tc.want {
			t.Fatal(got.Body.String())
		}
	}
	if err := os.WriteFile(filepath.Join(root, "objects", "source", f.ID+".00003"), []byte("XX"), 0600); err != nil {
		t.Fatal(err)
	}
	res := request(h, "POST", path, nil)
	dec := json.NewDecoder(res.Body)
	var event restoreEvent
	for dec.More() {
		event = restoreEvent{}
		if err := dec.Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.URL != "" {
			t.Fatal("issued ticket for corrupt file")
		}
	}
	if !strings.Contains(event.Error, "SHA-256") {
		t.Fatalf("missing final error %+v", event)
	}
	if paths, _ := filepath.Glob(filepath.Join(root, "restore-*")); len(paths) != 0 {
		t.Fatal(paths)
	}
}

// Keep part two in flight so that updates must arrive before the request completes.
type delayedRead struct{ backup.Local }

func (s delayedRead) Get(ctx context.Context, channel, key string, id int64, dst io.Writer) error {
	if strings.HasSuffix(key, ".00002") {
		<-ctx.Done()
		return ctx.Err()
	}
	return s.Local.Get(ctx, channel, key, id, dst)
}

func TestLiveProgressAndCancel(t *testing.T) {
	root := t.TempDir()
	svc, err := backup.Open(filepath.Join(root, "index"), delayedRead{backup.Local{Root: filepath.Join(root, "objects")}}, 4)
	if err != nil {
		t.Fatal(err)
	}
	f, err := svc.Upload(t.Context(), "source", "clip.mkv", 8, strings.NewReader("abcdefgh"))
	if err != nil {
		t.Fatal(err)
	}
	ui := New(svc, "local", 4, root, 3)
	defer ui.Close()
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		ui.ServeHTTP(w, r)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+"/api/files/"+f.ID+"/prepare?progress=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("no response while reading second part: %v", err)
	}
	defer res.Body.Close()
	dec := json.NewDecoder(res.Body)
	for {
		var event restoreEvent
		if err := dec.Decode(&event); err != nil || event.Total != 8 || event.URL != "" || event.Error != "" {
			t.Fatalf("expected updates before completion, got %+v %v", event, err)
		}
		if event.Done == 4 {
			break
		}
		if event.Done != 0 {
			t.Fatalf("unexpected partial count %d", event.Done)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("reader still blocked after cancellation")
	}
	if paths, _ := filepath.Glob(filepath.Join(root, "restore-*")); len(paths) != 0 {
		t.Fatal(paths)
	}
	if len(ui.pending) != 0 {
		t.Fatal("issued ticket after cancel")
	}
	if err := svc.Delete(t.Context(), f.ID); err != nil {
		t.Fatal("reader not released", err)
	}
}
