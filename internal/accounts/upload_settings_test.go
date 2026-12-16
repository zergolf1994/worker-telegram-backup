package accounts

import (
	"testing"
	"worker-telegram-backup/internal/config"
)

func TestUploadSettingsMigration(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	base := config.Config{Mode: "local", DataDir: dir, PartSize: 500000000, DownloadThreads: 3, DownloadParallelParts: 1, DownloadMaxThreads: 9}
	if err = db.SaveWorker(base); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"upload_threads", "upload_connections", "upload_parallel_parts", "upload_max_threads"} {
		if _, err = db.Exec("ALTER TABLE worker_config DROP COLUMN " + column); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err := db.WorkerConfig(base)
	if err != nil || c.UploadSettings != config.DefaultUploadSettings() {
		t.Fatal(c.UploadSettings, err)
	}
	c.UploadThreads = 16
	c.UploadConnections = 24
	c.UploadParallelParts = 3
	c.UploadMaxThreads = 20
	if err = db.SaveWorker(c); err != nil {
		t.Fatal(err)
	}
	got, err := db.WorkerConfig(base)
	if err != nil || got.UploadSettings != c.UploadSettings {
		t.Fatal(got.UploadSettings, err)
	}
	if p, n := got.UploadSettings.Plan(4); p != 3 || n != 6 {
		t.Fatal(p, n)
	}
	if p, n := got.UploadSettings.Plan(1); p != 1 || n != 16 {
		t.Fatal(p, n)
	}
	got.UploadThreads = 0
	if db.SaveWorker(got) == nil {
		t.Fatal("invalid upload threads accepted")
	}
}
