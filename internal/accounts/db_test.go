package accounts

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestMigrateAddAndReopen(t *testing.T) {
	dir := t.TempDir()
	old := []byte("test-legacy-session-secret")
	if err := os.WriteFile(filepath.Join(dir, "session.json"), old, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Import(77, 77); err != nil {
		t.Fatal(err)
	}
	settings, err := db.Settings()
	if err != nil || settings != (Settings{1, 1, 77, 77}) {
		t.Fatal(settings, err)
	}
	if err = db.Identify(1, 123, "Original"); err != nil {
		t.Fatal(err)
	}
	second, err := db.Add(456, "Uploader", []byte("second-telegram-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Add(456, "Duplicate", old); err == nil {
		t.Fatal("duplicate")
	}
	settings.Upload = second
	if err = db.Save(settings); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "worker.sqlite"))
	if err != nil || bytes.Contains(raw, old) || bytes.Contains(raw, []byte("second-telegram-secret")) {
		t.Fatal("session encryption", err)
	}
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Import(66, 22); err != nil {
		t.Fatal(err)
	}
	if got, err := db.Settings(); err != nil || got != settings {
		t.Fatal(got, err)
	}
	users, err := db.List()
	if err != nil || len(users) != 2 {
		t.Fatal(users, err)
	}
	for id, want := range map[int64]string{1: string(old), second: "second-telegram-secret"} {
		got, err := db.Session(id).LoadSession(t.Context())
		if err != nil || string(got) != want {
			t.Fatal("wrong user", id, err)
		}
	}
	if _, err = db.Exec("UPDATE accounts SET session=(SELECT session FROM accounts WHERE id=1) WHERE id=?", second); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Session(second).LoadSession(t.Context()); err == nil {
		t.Fatal("copied session accepted")
	}
}
func TestMissingKey(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Add(10, "First", []byte("session")); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err = os.Remove(filepath.Join(dir, "worker.key")); err != nil {
		t.Fatal(err)
	}
	if db, err = Open(dir); err == nil {
		db.Close()
		t.Fatal("lost key replaced")
	}
}
