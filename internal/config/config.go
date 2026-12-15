// Package config loads tinvoice's environment-level configuration.
//
// Only deployment concerns live here (listen address, data directory, time
// zone, cookies, logging). Everything about the business is edited in the UI
// and stored in the database.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	// Embed the tz database: the distroless image has none.
	_ "time/tzdata"
)

// Config is the validated environment configuration.
type Config struct {
	Addr         string         // TINVOICE_ADDR
	DataDir      string         // TINVOICE_DATA_DIR
	Location     *time.Location // TZ; decides "today" for due dates
	SecureCookie bool           // TINVOICE_SECURE_COOKIE
	SessionTTL   time.Duration  // TINVOICE_SESSION_TTL
	LogLevel     slog.Level     // TINVOICE_LOG_LEVEL
}

// Defaults (design §9).
const (
	DefaultAddr       = ":8080"
	DefaultDataDir    = "/data"
	DefaultTZ         = "UTC"
	DefaultSessionTTL = 720 * time.Hour
)

// Load reads configuration using getenv (os.Getenv in production) and
// validates every value. All problems are reported together.
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		Addr:       DefaultAddr,
		DataDir:    DefaultDataDir,
		SessionTTL: DefaultSessionTTL,
		LogLevel:   slog.LevelInfo,
	}
	var errs []error

	if v := strings.TrimSpace(getenv("TINVOICE_ADDR")); v != "" {
		cfg.Addr = v
	}
	if _, _, err := net.SplitHostPort(cfg.Addr); err != nil {
		errs = append(errs, fmt.Errorf("TINVOICE_ADDR: %q is not host:port (e.g. :8080)", cfg.Addr))
	}
	if v := strings.TrimSpace(getenv("TINVOICE_DATA_DIR")); v != "" {
		cfg.DataDir = v
	}

	tz := strings.TrimSpace(getenv("TZ"))
	if tz == "" {
		tz = DefaultTZ
	}
	if loc, err := time.LoadLocation(tz); err != nil {
		errs = append(errs, fmt.Errorf("TZ: unknown time zone %q", tz))
	} else {
		cfg.Location = loc
	}

	if v := strings.TrimSpace(getenv("TINVOICE_SECURE_COOKIE")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("TINVOICE_SECURE_COOKIE: %q is not true or false", v))
		}
		cfg.SecureCookie = b
	}

	if v := strings.TrimSpace(getenv("TINVOICE_SESSION_TTL")); v != "" {
		d, err := time.ParseDuration(v)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("TINVOICE_SESSION_TTL: %q is not a duration such as 720h", v))
		case d < time.Minute:
			errs = append(errs, fmt.Errorf("TINVOICE_SESSION_TTL: %s is too short (minimum 1m)", d))
		default:
			cfg.SessionTTL = d
		}
	}

	if v := strings.TrimSpace(getenv("TINVOICE_LOG_LEVEL")); v != "" {
		var lvl slog.Level
		if err := lvl.UnmarshalText([]byte(v)); err != nil {
			errs = append(errs, fmt.Errorf("TINVOICE_LOG_LEVEL: %q is not one of debug, info, warn, error", v))
		}
		cfg.LogLevel = lvl
	}

	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Paths inside the data directory.
func (c Config) DBPath() string     { return filepath.Join(c.DataDir, "tinvoice.db") }
func (c Config) UploadsDir() string { return filepath.Join(c.DataDir, "uploads") }
func (c Config) PDFsDir() string    { return filepath.Join(c.DataDir, "pdfs") }
func (c Config) BackupsDir() string { return filepath.Join(c.DataDir, "backups") }

// PrepareDataDir checks that the data directory exists and is writable, and
// creates its subdirectories. It does not create the data directory itself:
// a missing /data usually means the volume isn't mounted, and silently
// writing into the container's filesystem would lose data.
func (c Config) PrepareDataDir() error {
	fi, err := os.Stat(c.DataDir)
	if err != nil {
		return fmt.Errorf("data directory %s: %w (is the volume mounted?)", c.DataDir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("data directory %s is not a directory", c.DataDir)
	}
	probe, err := os.CreateTemp(c.DataDir, ".write-test-*")
	if err != nil {
		return fmt.Errorf("data directory %s is not writable: %w%s (check the volume path matches the dataset exactly, then its owner)",
			c.DataDir, err, ownershipHint(c.DataDir))
	}
	name := probe.Name()
	probe.Close()
	os.Remove(name)

	for _, d := range []string{c.UploadsDir(), c.PDFsDir(), c.BackupsDir()} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return fmt.Errorf("create %s: %w", d, err)
		}
	}
	return nil
}

// HealthcheckURL returns the URL the healthcheck subcommand should probe,
// derived from the listen address (":8080" → http://127.0.0.1:8080/healthz).
func (c Config) HealthcheckURL() (string, error) {
	host, port, err := net.SplitHostPort(c.Addr)
	if err != nil {
		return "", fmt.Errorf("TINVOICE_ADDR %q: %w", c.Addr, err)
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}
