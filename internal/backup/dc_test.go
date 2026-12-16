package backup

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

type receiptStore struct{ Local }

func (s receiptStore) Put(ctx context.Context, channel, key, name string, size int64, src io.Reader) (Receipt, error) {
	r, err := s.Local.Put(ctx, channel, key, name, size, src)
	switch {
	case strings.HasSuffix(key, ".00001"):
		r.DCID = 5
	case strings.HasSuffix(key, ".00002"):
		r.DCID = 4
	case strings.HasSuffix(key, ".json"):
		r.DCID = 2
	}
	return r, err
}

func TestDCOnUploadAndRecovery(t *testing.T) {
	root := t.TempDir()
	store := receiptStore{Local{Root: filepath.Join(root, "objects")}}
	s, err := Open(filepath.Join(root, "index"), store, 3)
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.Upload(t.Context(), "source", "clip.mp4", 8, strings.NewReader("ABCDEF12"))
	if err != nil {
		t.Fatal(err)
	}
	restored, err := Open(filepath.Join(root, "new-index"), store, 4)
	if err != nil {
		t.Fatal(err)
	}
	if err = restored.Reindex(t.Context()); err != nil {
		t.Fatal(err)
	}
	recovered, ok := restored.Find(f.ID)
	if !ok {
		t.Fatal("missing file")
	}
	for _, file := range []File{f, recovered} {
		if len(file.Parts) != 3 || file.Parts[0].DCID != 5 || file.Parts[1].DCID != 4 || file.Parts[2].DCID != 0 {
			t.Fatal("expected individual document DC values, including unknown")
		}
	}
	if err = restored.Restore(t.Context(), f.ID, 0, io.Discard); err != nil {
		t.Fatal(err)
	}
}
