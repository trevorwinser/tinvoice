package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Addr != ":8080" || cfg.DataDir != "/data" || cfg.SecureCookie ||
		cfg.SessionTTL != 720*time.Hour || cfg.LogLevel != slog.LevelInfo ||
		cfg.Location.String() != "UTC" {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadValues(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"TINVOICE_ADDR":          "127.0.0.1:9000",
		"TINVOICE_DATA_DIR":      "/srv/tinvoice",
		"TZ":                     "America/Toronto",
		"TINVOICE_SECURE_COOKIE": "true",
		"TINVOICE_SESSION_TTL":   "24h",
		"TINVOICE_LOG_LEVEL":     "debug",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Addr != "127.0.0.1:9000" || cfg.DataDir != "/srv/tinvoice" ||
		cfg.Location.String() != "America/Toronto" || !cfg.SecureCookie ||
		cfg.SessionTTL != 24*time.Hour || cfg.LogLevel != slog.LevelDebug {
		t.Errorf("unexpected config: %+v", cfg)
	}
}

func TestLoadReportsAllErrors(t *testing.T) {
	_, err := Load(env(map[string]string{
		"TINVOICE_ADDR":          "8080",
		"TZ":                     "Mars/Olympus",
		"TINVOICE_SECURE_COOKIE": "yes please",
		"TINVOICE_SESSION_TTL":   "30 days",
		"TINVOICE_LOG_LEVEL":     "loud",
	}))
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"TINVOICE_ADDR", "TZ", "TINVOICE_SECURE_COOKIE", "TINVOICE_SESSION_TTL", "TINVOICE_LOG_LEVEL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}

func TestLoadRejectsTinySessionTTL(t *testing.T) {
	if _, err := Load(env(map[string]string{"TINVOICE_SESSION_TTL": "5s"})); err == nil {
		t.Fatal("expected an error for a 5s session TTL")
	}
}

func TestPrepareDataDir(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{DataDir: dir}
	if err := cfg.PrepareDataDir(); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"uploads", "pdfs", "backups"} {
		if fi, err := os.Stat(filepath.Join(dir, sub)); err != nil || !fi.IsDir() {
			t.Errorf("%s not created: %v", sub, err)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".write-test") {
			t.Errorf("write probe left behind: %s", e.Name())
		}
	}
}

func TestPrepareDataDirMissing(t *testing.T) {
	cfg := Config{DataDir: filepath.Join(t.TempDir(), "not-mounted")}
	if err := cfg.PrepareDataDir(); err == nil || !strings.Contains(err.Error(), "mounted") {
		t.Fatalf("expected a 'mounted' hint, got %v", err)
	}
}

func TestPrepareDataDirIsFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (Config{DataDir: f}).PrepareDataDir(); err == nil {
		t.Fatal("expected an error when the data dir is a file")
	}
}

func TestHealthcheckURL(t *testing.T) {
	cases := map[string]string{
		":8080":          "http://127.0.0.1:8080/healthz",
		"0.0.0.0:8080":   "http://127.0.0.1:8080/healthz",
		"[::]:8080":      "http://127.0.0.1:8080/healthz",
		"10.0.0.5:30080": "http://10.0.0.5:30080/healthz",
	}
	for addr, want := range cases {
		got, err := Config{Addr: addr}.HealthcheckURL()
		if err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", addr, got, err, want)
		}
	}
}
