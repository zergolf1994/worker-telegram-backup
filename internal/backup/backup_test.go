package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

func TestSplitRestoreAndDelete(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	objects := Local{Root: root + "/objects"}
	service, err := Open(root+"/index", objects, 4)
	if err != nil {
		t.Fatal(err)
	}
	source := []byte("0123456789")
	file, err := service.Upload(ctx, "source", "ต้นฉบับ.mkv", int64(len(source)), bytes.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Parts) != 3 || file.Parts[2].Size != 2 || file.SHA256 != fmt.Sprintf("%x", sha256.Sum256(source)) {
		t.Fatalf("incorrect parts: %+v", file)
	}
	// A cold start with only the remote manifests must recover the catalog.
	service, err = Open(root+"/new-index", objects, 8)
	if err != nil {
		t.Fatal(err)
	}
	if err = service.Reindex(ctx); err != nil {
		t.Fatal(err)
	}
	if len(service.List()) != 1 {
		t.Fatal("lost manifest")
	}
	for i, expected := range []string{"0123456789", "0123", "4567", "89"} {
		var out bytes.Buffer
		if err := service.Restore(ctx, file.ID, i, &out); err != nil || out.String() != expected {
			t.Fatalf("part %d: %q %v", i, out.String(), err)
		}
	}
	if err := service.Delete(ctx, file.ID); err != nil {
		t.Fatal(err)
	}
	if err = service.Reindex(ctx); err != nil || len(service.List()) != 0 {
		t.Fatal("deleted backup returned", err)
	}
	if entries, err := os.ReadDir(root + "/objects/source"); err != nil || len(entries) != 0 {
		t.Fatalf("remote leftovers: %v %v", entries, err)
	}
}

func TestRestoreFileRejectsWrongWholeDigest(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root+"/index", Local{Root: root + "/objects"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.Upload(t.Context(), "source", "test.mkv", 7, strings.NewReader("abcdefg"))
	if err != nil {
		t.Fatal(err)
	}
	f.SHA256 = strings.Repeat("0", 64)
	if err := s.save(f); err != nil {
		t.Fatal(err)
	}
	tmp, err := os.CreateTemp(root, "restore-*")
	if err != nil {
		t.Fatal(err)
	}
	defer tmp.Close()
	if err := s.RestoreFile(t.Context(), f.ID, 0, tmp, 3, nil); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("accepted incorrect file digest: %v", err)
	}
}

// sharedStore puts both categories in one physical directory and enumerates it once.
type sharedStore struct{ Local }

func (s sharedStore) SharedChannel() bool { return true }
func (s sharedStore) DocumentSizes(ctx context.Context, _ string, refs []DocumentRef) ([]int64, error) {
	return s.Local.DocumentSizes(ctx, "source", refs)
}
func (s sharedStore) Put(ctx context.Context, _ string, key, name string, size int64, src io.Reader) (Receipt, error) {
	return s.Local.Put(ctx, "source", key, name, size, src)
}
func (s sharedStore) Get(ctx context.Context, _ string, key string, id int64, dst io.Writer) error {
	return s.Local.Get(ctx, "source", key, id, dst)
}
func (s sharedStore) Delete(ctx context.Context, _ string, key string, id int64) error {
	return s.Local.Delete(ctx, "source", key, id)
}

func TestSharedChannel(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store := sharedStore{Local{Root: root + "/objects"}}
	s, err := Open(root+"/index", store, 3)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Upload(ctx, "source", "clip.mkv", 6, strings.NewReader("source"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Upload(ctx, "processed", "clip.mkv", 6, strings.NewReader("output"))
	if err != nil {
		t.Fatal(err)
	}
	s, err = Open(root+"/rebuilt", store, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Reindex(ctx); err != nil {
		t.Fatal(err)
	}
	if len(s.List()) != 2 {
		t.Fatal("expected both categories")
	}
	for _, f := range []File{a, b} {
		restored, ok := s.Find(f.ID)
		if !ok || restored.Channel != f.Channel {
			t.Fatal("category changed", f.Channel)
		}
	}
	// The same physical layout must still fail validation in separate-channel mode.
	strict, err := Open(root+"/strict", store.Local, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(strict.Reindex(ctx), ErrIntegrity) {
		t.Fatal("wrong category accepted in two-channel mode")
	}
	if err = s.Delete(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	if err = s.Restore(ctx, b.ID, 0, &data); err != nil || data.String() != "output" {
		t.Fatal("other category damaged", err)
	}
	if err = s.Reindex(ctx); err != nil || len(s.List()) != 1 {
		t.Fatal("deleted item returned", err)
	}
}

type flakyStore struct {
	Local
	failDelete bool
}

func (s *flakyStore) Delete(ctx context.Context, channel, key string, id int64) error {
	if s.failDelete {
		return errors.New("offline")
	}
	return s.Local.Delete(ctx, channel, key, id)
}

func TestCorruptionAndRetry(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote := &flakyStore{Local: Local{Root: root + "/objects"}}
	service, err := Open(root+"/index", remote, 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Upload(ctx, "source", "../unsafe", 1, strings.NewReader("a")); err == nil {
		t.Fatal("accepted traversal")
	}
	if _, err = service.Upload(ctx, "processed", "short.mkv", 9, strings.NewReader("abcd")); err == nil {
		t.Fatal("accepted truncated input")
	}
	if len(service.List()) != 0 {
		t.Fatal("truncated file listed")
	}
	file, err := service.Upload(ctx, "processed", "test.mkv", 4, strings.NewReader("data"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(root+"/objects/processed/"+partKey(file.ID, 1), []byte("oops"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = service.Restore(ctx, file.ID, 0, &bytes.Buffer{}); err == nil {
		t.Fatal("corruption was not detected")
	}
	remote.failDelete = true
	if service.Delete(ctx, file.ID) == nil {
		t.Fatal("reported success on deletion failure")
	}
	remote.failDelete = false
	service, err = Open(root+"/index", remote, 4)
	if err != nil {
		t.Fatal(err)
	}
	if service.List()[0].State != "deleting" {
		t.Fatal("missing pending delete")
	}
	if err = service.Delete(ctx, file.ID); err != nil {
		t.Fatal(err)
	}
}
