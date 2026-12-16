package config

import "testing"

func TestDownloadConcurrencyLimits(t *testing.T) {
	t.Setenv("BACKUP_MODE", "local")
	for _, tc := range []struct {
		parts, threads string
		p, t           int
	}{
		{"", "", 1, 9}, {"1", "2", 1, 2}, {"8", "32", 8, 32},
	} {
		t.Setenv("DOWNLOAD_PARALLEL_PARTS", tc.parts)
		t.Setenv("DOWNLOAD_MAX_THREADS", tc.threads)
		c, err := legacyFromEnv()
		if err != nil || c.DownloadParallelParts != tc.p || c.DownloadMaxThreads != tc.t {
			t.Fatalf("unexpected limits %d %d: %v", c.DownloadParallelParts, c.DownloadMaxThreads, err)
		}
	}
	for key, invalid := range map[string]string{"DOWNLOAD_PARALLEL_PARTS": "9", "DOWNLOAD_MAX_THREADS": "33"} {
		for _, value := range []string{"0", "-1", "x", invalid} {
			t.Setenv(key, value)
			if _, err := legacyFromEnv(); err == nil {
				t.Errorf("accepted %s=%s", key, value)
			}
		}
		t.Setenv(key, "")
	}
}

func TestInvalidDownloadThreads(t *testing.T) {
	t.Setenv("BACKUP_MODE", "local")
	for value, want := range map[string]int{"": 3, "1": 1, "4": 4} {
		t.Setenv("DOWNLOAD_THREADS", value)
		if cfg, err := legacyFromEnv(); err != nil || cfg.DownloadThreads != want {
			t.Fatalf("threads %q: got %d, %v", value, cfg.DownloadThreads, err)
		}
	}
	for _, value := range []string{"0", "-1", "5", "auto"} {
		t.Setenv("DOWNLOAD_THREADS", value)
		if _, err := legacyFromEnv(); err == nil {
			t.Errorf("accepted download threads %q", value)
		}
	}
}

func TestDecimalMB(t *testing.T) {
	t.Setenv("BACKUP_MODE", "local")
	t.Setenv("PART_SIZE_MIB", "1800")
	t.Setenv("PART_SIZE_MB", "50")
	cfg, err := legacyFromEnv()
	if err != nil || cfg.PartSize != 50000000 {
		t.Fatalf("size %d err %v", cfg.PartSize, err)
	}
	for _, s := range []string{"xyz", "0", "-10", "1901"} {
		t.Setenv("PART_SIZE_MB", s)
		if _, err := legacyFromEnv(); err == nil {
			t.Fatal(s)
		}
	}
	t.Setenv("PART_SIZE_MB", "")
	cfg, err = legacyFromEnv()
	if err != nil || cfg.PartSize != 1800<<20 {
		t.Fatal("legacy setting changed")
	}
}
