// Command tinvoice is a small, self-hosted invoicing app.
//
// Run `tinvoice help` for the commands: the server, its maintenance
// commands, and the client commands that read a server over its API.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/trevorwinser/tinvoice/internal/cli"
	"github.com/trevorwinser/tinvoice/internal/config"
	"github.com/trevorwinser/tinvoice/internal/store"
	"github.com/trevorwinser/tinvoice/internal/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run executes one subcommand. ctx is cancelled on SIGINT/SIGTERM.
func run(ctx context.Context, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	if slices.Contains(cli.Commands, cmd) {
		return cli.Run(ctx, cmd, args[1:], cli.Env{
			Getenv: getenv, Stdin: stdin, Stdout: stdout, Stderr: stderr,
			HomeDir: homeDir(getenv), ReadSecret: readSecret(stdin), Version: version,
		})
	}
	switch cmd {
	case "server", "serve":
		return serve(ctx, getenv, stdout, stderr)
	case "healthcheck":
		return healthcheck(getenv, stderr)
	case "reset-password":
		return resetPassword(ctx, args[1:], getenv, stdin, stdout, stderr)
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, "tinvoice", version)
		return 0
	case "help", "--help", "-h":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "tinvoice: unknown command %q\n\n%s", cmd, usage)
		return 2
	}
}

const usage = `Usage: tinvoice COMMAND

Server commands:
  tinvoice [server]        run the web server (the default; "serve" also works)
  tinvoice healthcheck     probe the running server; exit 0 if healthy
  tinvoice reset-password  set a new password for the account
                           (prompts; or pass --password-stdin)
  tinvoice version         print the version

  The server's configuration comes from environment variables; see
  docs/design.md §9.

` + cli.Usage

// homeDir finds the home folder from the environment, as os.UserHomeDir
// does, but through getenv so tests control it.
func homeDir(getenv func(string) string) func() (string, error) {
	return func() (string, error) {
		v := "HOME"
		if runtime.GOOS == "windows" {
			v = "USERPROFILE"
		}
		if h := getenv(v); h != "" {
			return h, nil
		}
		return "", fmt.Errorf("%s is not set", v)
	}
}

// readSecret reads a token without echoing it when stdin is a terminal.
func readSecret(stdin io.Reader) func(string) (string, bool, error) {
	return func(string) (string, bool, error) {
		f, ok := stdin.(*os.File)
		if !ok || !term.IsTerminal(int(f.Fd())) {
			return "", false, nil
		}
		b, err := term.ReadPassword(int(f.Fd()))
		return string(b), true, err
	}
}

func serve(ctx context.Context, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := config.Load(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "tinvoice: invalid configuration:\n%v\n", err)
		return 1
	}
	log := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	log.Info("starting tinvoice",
		"version", version, "addr", cfg.Addr, "data_dir", cfg.DataDir, "tz", cfg.Location.String())

	if err := cfg.PrepareDataDir(); err != nil {
		log.Error("data directory not usable", "err", err)
		return 1
	}
	db, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		log.Error("open database", "err", err)
		return 1
	}
	defer db.Close()

	n, err := store.Migrate(ctx, db.W, store.Migrations, store.MigrateOptions{
		BackupDir: cfg.BackupsDir(), AppVersion: version, Logger: log,
	})
	if err != nil {
		log.Error("database migration failed; not starting", "err", err)
		return 1
	}
	log.Info("database ready", "path", cfg.DBPath(), "migrations_applied", n)

	srv := &http.Server{
		Addr: cfg.Addr,
		Handler: web.New(web.Deps{
			Store:        db,
			Logger:       log,
			Version:      version,
			SecureCookie: cfg.SecureCookie,
			SessionTTL:   cfg.SessionTTL,
			Location:     cfg.Location,
			DataDir:      cfg.DataDir,
			UploadsDir:   cfg.UploadsDir(),
			PDFsDir:      cfg.PDFsDir(),
		}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	go cleanSessions(ctx, db, log)

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "addr", cfg.Addr)

	select {
	case err := <-errc:
		log.Error("server stopped", "err", err)
		return 1
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("graceful shutdown failed", "err", err)
		return 1
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("server error", "err", err)
		return 1
	}
	log.Info("stopped")
	return 0
}

// healthcheck is the container HEALTHCHECK: the distroless image has no curl.
func healthcheck(getenv func(string) string, stderr io.Writer) int {
	cfg, err := config.Load(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return 1
	}
	url, err := cfg.HealthcheckURL()
	if err != nil {
		fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return 1
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "healthcheck: %s returned %s\n", url, resp.Status)
		return 1
	}
	return 0
}

// cleanSessions deletes expired sessions every hour until ctx is done.
func cleanSessions(ctx context.Context, db *store.DB, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n, err := db.DeleteExpiredSessions(ctx, time.Now()); err != nil {
			if ctx.Err() == nil {
				log.Warn("delete expired sessions", "err", err)
			}
		} else if n > 0 {
			log.Info("expired sessions deleted", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
