//go:build large

package backup

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type sampleVideo struct{ offset int64 }

func (v *sampleVideo) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte((v.offset + int64(i)) % 251)
	}
	v.offset += int64(len(p))
	return len(p), nil
}

func TestLargeParallelRestore(t *testing.T) {
	root := t.TempDir()
	store := Local{Root: filepath.Join(root, "objects")}
	s, err := Open(filepath.Join(root, "index"), store, 800<<20)
	if err != nil {
		t.Fatal(err)
	}
	const total int64 = (2 << 30) + 321
	input := sha256.New()
	f, err := s.Upload(t.Context(), "source", "large.mp4", total, io.TeeReader(io.LimitReader(&sampleVideo{}, total), input))
	if err != nil || len(f.Parts) != 3 {
		t.Fatal(err, len(f.Parts))
	}
	dst, err := os.CreateTemp(root, "restore-*")
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if err = s.RestoreFile(t.Context(), f.ID, 0, dst, 3, nil); err != nil {
		t.Fatal(err)
	}
	got := sha256.New()
	n, err := io.Copy(got, io.NewSectionReader(dst, 0, total))
	if err != nil || n != total || string(got.Sum(nil)) != string(input.Sum(nil)) {
		t.Fatalf("bad output %d: %v", n, err)
	}
	t.Logf("verified %d bytes, 3 parts, SHA-256 %x", n, got.Sum(nil))
}

// Opt in explicitly: the local backend requires just over 2 GiB of free disk.
func TestLargeVideo(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	const total int64 = (2 << 30) + 321
	const limit int64 = 1800 << 20
	store := Local{Root: filepath.Join(root, "objects")}
	s, err := Open(filepath.Join(root, "index"), store, limit)
	if err != nil {
		t.Fatal(err)
	}
	original := sha256.New()
	source := io.TeeReader(io.LimitReader(&sampleVideo{}, total), original)
	f, err := s.Upload(ctx, "source", "large.mkv", total, source)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Parts) != 2 || f.Parts[0].Size != limit || f.Parts[1].Size != total-limit {
		t.Fatal(f.Parts)
	}
	restored := sha256.New()
	if err = s.Restore(ctx, f.ID, 0, restored); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%x", restored.Sum(nil)) != fmt.Sprintf("%x", original.Sum(nil)) {
		t.Fatal("restored SHA-256 mismatch")
	}
	t.Logf("%d bytes, %d parts, SHA-256 %x", total, len(f.Parts), restored.Sum(nil))
	if err = s.Delete(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
}
