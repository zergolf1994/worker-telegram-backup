package accounts

import (
	"bytes"
	"context"
	"testing"
)

func TestBotAccountSurvivesUpgrade(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Add(111, "User", []byte("old-user-session")); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("ALTER TABLE accounts DROP COLUMN is_bot"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("fake-bot-saved-mtproto-session")
	id, err := db.AddAccount(Account{UserID: 777, Name: "Example", Bot: true}, data)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	all, err := db.List()
	if err != nil || len(all) != 2 || all[0].Bot || !all[1].Bot || all[1].ID != id {
		t.Fatal(all, err)
	}
	var sealed []byte
	if err = db.QueryRow("SELECT session FROM accounts WHERE id=?", id).Scan(&sealed); err != nil || bytes.Contains(sealed, data) {
		t.Fatal("session not sealed", err)
	}
	restored, err := db.Session(id).LoadSession(context.Background())
	if err != nil || !bytes.Equal(restored, data) {
		t.Fatal("session did not round trip", err)
	}
}
