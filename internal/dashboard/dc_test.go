package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"worker-telegram-backup/internal/backup"
)

type dcStore struct {
	backup.Local
	failed   bool
	requests int
}

func (*dcStore) CurrentDC() int { return 5 }
func (*dcStore) InspectDC(context.Context) (backup.DCInfo, error) {
	return backup.DCInfo{Current: 5, Nearest: 4, Country: "DE", ElapsedMS: 32}, nil
}
func (s *dcStore) LookupDC(_ context.Context, channel string, refs []backup.DocumentRef) ([]int, error) {
	s.requests++
	if s.failed {
		return nil, errors.New("Telegram unreachable")
	}
	if channel != "processed" || len(refs) != 3 || !strings.HasSuffix(refs[2].Key, ".00003") {
		return nil, errors.New("bad message refs")
	}
	return []int{4, 5, 0}, nil
}
func (s *dcStore) Get(context.Context, string, string, int64, io.Writer) error {
	panic("DC check must never download bytes")
}

func TestDashboardDC(t *testing.T) {
	root := t.TempDir()
	remote := &dcStore{Local: backup.Local{Root: filepath.Join(root, "objects")}}
	index := filepath.Join(root, "index")
	s, err := backup.Open(index, remote, 4)
	if err != nil {
		t.Fatal(err)
	}
	ui := New(s, "telegram", 4, root, 3)
	defer ui.Close()
	f, err := s.Upload(t.Context(), "processed", "video.mkv", 10, bytes.NewBufferString("0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _ := s.Find(f.ID)
	r := request(ui, "GET", "/api/files", nil)
	if r.Code != 200 || !strings.Contains(r.Body.String(), "\"currentDC\":5") || remote.requests != 0 {
		t.Fatal("list should not query the network")
	}
	r = request(ui, "POST", "/api/dc", nil)
	var info backup.DCInfo
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &info) != nil || info.Current != 5 || info.Nearest != 4 || info.Country != "DE" {
		t.Fatal(r.Body.String())
	}
	path := "/api/files/" + f.ID + "/dc"
	r = request(ui, "POST", path, nil)
	if r.Code != 200 || remote.requests != 1 {
		t.Fatal(r.Code, r.Body.String())
	}
	if snapshot.Parts[0].DCID != 0 {
		t.Fatal("modified old snapshot")
	}
	remote.failed = true
	if r = request(ui, "POST", path, nil); r.Code != http.StatusBadGateway {
		t.Fatal(r.Code)
	}
	s, err = backup.Open(index, remote, 4)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.Find(f.ID)
	if got.Parts[0].DCID != 4 || got.Parts[1].DCID != 5 || got.Parts[2].DCID != 0 || got.SHA256 != f.SHA256 || got.DCCheckedAt == "" {
		t.Fatal("cache or integrity fields incorrect")
	}
	if r = request(ui, "POST", "/api/files/missing/dc", nil); r.Code != 404 {
		t.Fatal(r.Code)
	}
}

func TestLocalDCUnavailable(t *testing.T) {
	h, _ := setup(t)
	if r := request(h, "POST", "/api/dc", nil); r.Code != http.StatusNotImplemented {
		t.Fatal(r.Code)
	}
}
