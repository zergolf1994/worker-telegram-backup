package accounts

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"worker-telegram-backup/internal/config"
)

func TestImportWorkerSettingsOnlyOnce(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BACKUP_MODE", "telegram")
	t.Setenv("DATA_DIR", dir)
	t.Setenv("TELEGRAM_API_ID", "645332")
	t.Setenv("TELEGRAM_API_HASH", "0123456789abcdef0123456789abcdef")
	t.Setenv("TELEGRAM_PHONE", "+66876543210")
	t.Setenv("PART_SIZE_MB", "500")
	t.Setenv("DOWNLOAD_THREADS", "3")
	t.Setenv("DOWNLOAD_PARALLEL_PARTS", "1")
	t.Setenv("DOWNLOAD_MAX_THREADS", "9")
	base, err := config.Bootstrap()
	if err != nil {
		t.Fatal(err)
	}
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	first, err := db.WorkerConfig(base)
	if err != nil || first.Phone != "+66876543210" || first.APIID != 645332 || first.PartSize != 500000000 || first.DownloadParallelParts != 1 || !first.Ready() {
		t.Fatal("wrong import", err)
	}
	db.Close()
	raw, err := os.ReadFile(filepath.Join(dir, "worker.sqlite"))
	if err != nil || bytes.Contains(raw, []byte(first.APIHash)) || bytes.Contains(raw, []byte(first.Phone)) {
		t.Fatal("stored plaintext", err)
	}
	t.Setenv("TELEGRAM_API_ID", "invalid")
	t.Setenv("DOWNLOAD_THREADS", "99")
	t.Setenv("TELEGRAM_PHONE", "")
	db, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	again, err := db.WorkerConfig(base)
	if err != nil || again != first {
		t.Fatal("lost config or re-imported", err)
	}
}
func TestCleanWorkerNeedsSetup(t *testing.T) {
	for _, name := range []string{"BACKUP_MODE", "PART_SIZE_MB", "PART_SIZE_MIB", "DOWNLOAD_THREADS", "DOWNLOAD_PARALLEL_PARTS", "DOWNLOAD_MAX_THREADS", "TELEGRAM_API_ID", "TELEGRAM_API_HASH", "TELEGRAM_PHONE"} {
		t.Setenv(name, "")
	}
	base, err := config.Bootstrap()
	if err != nil {
		t.Fatal(err)
	}
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err := db.WorkerConfig(base)
	if err != nil || c.Ready() || c.Mode != "telegram" || c.PartSize != 500000000 || c.DownloadParallelParts != 1 || c.DownloadThreads != 3 || c.DownloadMaxThreads != 9 {
		t.Fatal("fresh setup", err)
	}
}
