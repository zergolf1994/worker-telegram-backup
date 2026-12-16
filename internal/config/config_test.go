package config

import "testing"

func TestDashboardHost(t *testing.T) {
	t.Setenv("BACKUP_MODE", "local")
	t.Setenv("DASHBOARD_PORT", "8896")
	for host, want := range map[string]string{"": "127.0.0.1:8896", "127.0.0.1": "127.0.0.1:8896", "0.0.0.0": "0.0.0.0:8896"} {
		t.Setenv("DASHBOARD_HOST", host)
		c, err := Bootstrap()
		if err != nil || c.Address != want {
			t.Fatalf("host %q gave %q, %v", host, c.Address, err)
		}
	}
	t.Setenv("DASHBOARD_HOST", "0.0.0.0:1234")
	if _, err := Bootstrap(); err == nil {
		t.Fatal("invalid dashboard host accepted")
	}
}

func legacyFromEnv() (Config, error) {
	c, err := Bootstrap()
	if err != nil {
		return c, err
	}
	return Legacy(c)
}

func TestSettings(t *testing.T) {
	t.Setenv("BACKUP_MODE", "telegram")
	t.Setenv("TELEGRAM_API_ID", "123")
	t.Setenv("TELEGRAM_API_HASH", "0123456789abcdef0123456789abcdef")
	t.Setenv("TELEGRAM_SOURCE_CHANNEL_ID", "")
	t.Setenv("TELEGRAM_PROCESSED_CHANNEL_ID", "")
	t.Setenv("PART_SIZE_MB", "")
	t.Setenv("PART_SIZE_MIB", "1800")
	cfg, err := legacyFromEnv()
	if err != nil || cfg.PartSize != 1800<<20 {
		t.Fatal("telegram must start without channels", err)
	}
	t.Setenv("TELEGRAM_SOURCE_CHANNEL_ID", "obsolete")
	if _, err = legacyFromEnv(); err != nil {
		t.Fatal("legacy settings should not affect normal config", err)
	}
	t.Setenv("BACKUP_MODE", "local")
	if _, err := legacyFromEnv(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PART_SIZE_MIB", "2001")
	if _, err := legacyFromEnv(); err == nil {
		t.Fatal("oversized parts accepted")
	}
}
