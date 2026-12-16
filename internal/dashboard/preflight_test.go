package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"worker-telegram-backup/internal/backup"
)

type countedReads struct {
	backup.Local
	reads atomic.Int32
}

func (s *countedReads) Get(ctx context.Context, channel, key string, id int64, dst io.Writer) error {
	s.reads.Add(1)
	return s.Local.Get(ctx, channel, key, id, dst)
}

func TestMissingPartsStopBeforeDownload(t *testing.T) {
	root := t.TempDir()
	store := &countedReads{Local: backup.Local{Root: filepath.Join(root, "objects")}}
	svc, err := backup.Open(filepath.Join(root, "index"), store, 3)
	if err != nil {
		t.Fatal(err)
	}
	file, err := svc.Upload(t.Context(), "source", "test.mp4", 10, strings.NewReader("0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".00002", ".00004"} {
		if err := os.Remove(filepath.Join(store.Root, "source", file.ID+suffix)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(store.Root, "source", file.ID+".00003"), []byte("X"), 0600); err != nil {
		t.Fatal(err)
	}
	ui := New(svc, "local", 3, root, 3)
	defer ui.Close()
	path := "/api/files/" + file.ID + "/prepare"
	for _, query := range []string{"", "?progress=1"} {
		res := request(ui, "POST", path+query, nil)
		body := res.Body.String()
		if store.reads.Load() != 0 || strings.Contains(body, "/api/downloads/") || !strings.Contains(body, ".002") || !strings.Contains(body, ".003") || !strings.Contains(body, ".004") {
			t.Errorf("expected every missing or wrong-sized part before media, got %d reads, %s", store.reads.Load(), body)
		}
	}
	if paths, _ := filepath.Glob(filepath.Join(root, "restore-*")); len(paths) > 0 {
		t.Fatal(paths)
	}
	res := request(ui, "POST", path+"?part=4", nil)
	if res.Code != 404 || !strings.Contains(res.Body.String(), ".004") || store.reads.Load() != 0 {
		t.Errorf("wrong part number after selection: %s", res.Body.String())
	}
	res = request(ui, "POST", path+"?part=1", nil)
	var ticket struct{ URL string }
	if err := json.Unmarshal(res.Body.Bytes(), &ticket); err != nil || ticket.URL == "" {
		t.Fatal(res.Body.String())
	}
	if got := request(ui, "GET", ticket.URL, nil); got.Body.String() != "012" {
		t.Fatal(got.Body.String())
	}
}
