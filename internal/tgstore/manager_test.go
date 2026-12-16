package tgstore

import (
	"errors"
	"github.com/gotd/td/tg"
	"testing"
	"time"
	"worker-telegram-backup/internal/accounts"
	"worker-telegram-backup/internal/backup"
	"worker-telegram-backup/internal/config"
)

func TestRandomPoolAndAccountAccess(t *testing.T) {
	dir := t.TempDir()
	db, err := accounts.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := NewManager(t.Context(), config.Config{DataDir: dir, PartSize: 10, DownloadMaxThreads: 3}, db)
	defer m.Close()
	all := accounts.Permissions{Upload: true, Download: true, Stream: true, Delete: true}
	p := accounts.Routing{Main: 1, Storage: 99, Roles: map[int64]accounts.Permissions{}}
	for _, id := range []int64{1, 2, 3, 4} {
		if _, err = db.Add(id, "test", []byte("fake")); err != nil {
			t.Fatal(err)
		}
		ch := &tg.Channel{ID: 99, Broadcast: true, Creator: id == 2, AccessHash: id * 100}
		if id == 3 {
			ch.AdminRights.PostMessages = true
			ch.AdminRights.DeleteMessages = true
		}
		m.users[id] = &connection{account: accounts.Account{ID: id, UserID: id + 20}, state: "online", store: &Store{}, channels: map[int64]*tg.Channel{99: ch}}
		p.Roles[id] = all
	}
	delete(m.users[4].channels, 99)
	p.Roles[1] = accounts.Permissions{Stream: true}
	p.Roles[4] = accounts.Permissions{}
	if _, err = m.Configure(p); err != nil {
		t.Fatal(err)
	}
	r := &route{manager: m, settings: m.Selected()}
	snap := m.Snapshot()
	if !snap.Users[1].Channels[0].Owner || snap.Users[0].Channels[0].Allowed.Upload || snap.Users[3].Accessible || snap.Pool.Upload != 2 || snap.Pool.Stream != 3 || snap.Pool.Download != 2 {
		t.Fatal(snap)
	}
	seen := map[int64]bool{}
	for range 80 {
		ctx, err := r.Begin(t.Context(), backup.UploadJob)
		if err != nil {
			t.Fatal(err)
		}
		s, err := r.resolve(ctx, backup.UploadJob)
		if err != nil {
			t.Fatal(err)
		}
		hash := s.channels["source"].AccessHash
		if hash != 200 && hash != 300 {
			t.Fatalf("access denied account chosen %d", hash)
		}
		seen[hash] = true
		for range 5 {
			next, err := r.resolve(ctx, backup.UploadJob)
			if err != nil || next.channels["processed"].AccessHash != hash {
				t.Fatal("switched during job", err)
			}
		}
		if _, err = r.resolve(ctx, backup.StreamJob); err == nil {
			t.Fatal("operation bypass")
		}
	}
	if len(seen) != 2 {
		t.Fatal("fixed route", seen)
	}
	m.users[1].dc, m.users[2].dc, m.users[3].dc = 4, 5, 4
	for _, tc := range []struct {
		target int
		want   int64
	}{{4, 300}, {5, 200}} {
		for range 24 {
			ctx, err := r.begin(t.Context(), backup.UploadJob, tc.target)
			if err != nil {
				t.Fatal(err)
			}
			st, err := r.resolve(ctx, backup.UploadJob)
			if err != nil || st.channels["source"].AccessHash != tc.want {
				t.Fatal("wrong DC or permissions", err)
			}
		}
	}
	m.users[2].wait = time.Now().Add(time.Minute)
	ctx4, err := r.begin(t.Context(), backup.UploadJob, 5)
	if err != nil || ctx4.Value(pinKey{}).(pinned).user != m.users[3] {
		t.Fatal("unavailable DC should still allow explicit trial with the eligible user", err)
	}
	m.users[3].state = "offline"
	if _, err = r.Begin(t.Context(), backup.UploadJob); err == nil {
		t.Fatal("ineligible writer")
	}
	if _, err = r.Begin(t.Context(), backup.DownloadJob); err == nil {
		t.Fatal("stream-only used for restore")
	}
	if _, err = r.Begin(t.Context(), backup.StreamJob); err != nil {
		t.Fatal(err)
	}
	m.users[3].state = "online"
	ctx, err := r.Begin(t.Context(), backup.UploadJob)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.resolve(ctx, backup.DeleteJob); err != nil {
		t.Fatal("upload cleanup failed", err)
	}
	delete(m.users[3].channels, 99)
	if _, err = r.resolve(ctx, backup.UploadJob); !errors.Is(err, ErrAccess) {
		t.Fatal("lost permission", err)
	}
	p = m.Selected()
	p.Storage = 42
	if _, err = m.Configure(p); err == nil {
		t.Fatal("accepted inaccessible channel")
	}
	if m.Selected().Storage != 99 {
		t.Fatal("changed route after failure")
	}
}
