package accounts

import (
	"testing"
	"worker-telegram-backup/internal/config"
)

func TestUpgradeWorkerUploadRoute(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	base := config.Config{Mode: "telegram", DataDir: dir}
	cfg := config.Config{Mode: "telegram", DataDir: dir, PartSize: 500000000, DownloadThreads: 3, DownloadParallelParts: 1, DownloadMaxThreads: 9, APIID: 123456, APIHash: "0123456789abcdef0123456789abcdef"}
	if err = db.SaveWorker(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("ALTER TABLE worker_config DROP COLUMN upload_dc; ALTER TABLE worker_config DROP COLUMN upload_media_only;"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.WorkerConfig(base)
	cfg.Version++
	if err != nil || got != cfg {
		t.Fatal("legacy config changed", err)
	}
	got.UploadDC = 4
	got.UploadMediaOnly = true
	if err = db.SaveWorker(got); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	saved, err := db.WorkerConfig(base)
	got.Version++
	if err != nil || saved != got {
		t.Fatal("route did not persist", err)
	}
	saved.UploadDC = 5
	if err = db.SaveWorker(saved); err == nil {
		t.Fatal("media-only must be DC4")
	}
}
