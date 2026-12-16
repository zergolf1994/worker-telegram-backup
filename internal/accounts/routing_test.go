package accounts

import "testing"

func TestMigrateToStorage(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{10, 20} {
		if _, err = db.Add(id, "member", []byte("session")); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Save(Settings{Upload: 2, Download: 1, Source: 77, Processed: 77}); err != nil {
		t.Fatal(err)
	}
	p, err := db.Routing()
	if err != nil || p.Main != 1 || p.Storage != 77 || !p.Roles[1].Stream || !p.Roles[2].Stream {
		t.Fatal(p, err)
	}
	p.Main = 2
	p.Roles[1] = Permissions{Stream: true}
	if err = db.SaveRouting(p); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, err = db.Routing()
	if err != nil || p.Main != 2 || p.Roles[1].Download || !p.Roles[1].Stream {
		t.Fatal(p, err)
	}
	if err = db.Forget(2); err == nil {
		t.Fatal("forgot main")
	}
	if err = db.Forget(1); err != nil {
		t.Fatal(err)
	}
	if p, err = db.Routing(); err != nil || len(p.Roles) != 1 {
		t.Fatal(p, err)
	}
}
