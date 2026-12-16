package backup

import (
	"path/filepath"
	"strings"
	"testing"
	"worker-telegram-backup/internal/accounts"
)

func TestSQLiteSharedIndex(t *testing.T) {
	dir := t.TempDir()
	db, err := accounts.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := Local{Root: filepath.Join(dir, "objects")}
	old, err := Open(filepath.Join(dir, "telegram-77-77", "index"), st, 2)
	if err != nil {
		t.Fatal(err)
	}
	file, err := old.Upload(t.Context(), "source", "old.mp4", 4, strings.NewReader("test"))
	if err != nil {
		t.Fatal(err)
	}
	open := func(src, proc int64) *Service {
		s, err := OpenSQLite(db.DB, dir, src, proc, st, 2)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open(77, 77)
	if _, ok := s.Find(file.ID); !ok {
		t.Fatal("missing migrated file")
	}
	if _, err = s.Upload(t.Context(), "processed", "new.mkv", 5, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	if n := len(open(77, 88).List()); n != 1 {
		t.Fatal(n)
	}
	if n := len(open(88, 88).List()); n != 0 {
		t.Fatal(n)
	}
	s = open(77, 77)
	if len(s.List()) != 2 {
		t.Fatal("file lost")
	}
	if err = s.Delete(t.Context(), file.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := open(77, 77).Find(file.ID); ok {
		t.Fatal("resurrected deleted file")
	}
}
