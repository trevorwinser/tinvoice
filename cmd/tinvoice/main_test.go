package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/auth"
	"github.com/trevorwinser/tinvoice/internal/store"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestVersionAndUnknownCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"version"}, envMap(nil), nil, &out, &errb); code != 0 {
		t.Fatalf("version exit %d", code)
	}
	if !strings.Contains(out.String(), "tinvoice dev") {
		t.Errorf("version output %q", out.String())
	}
	if code := run(context.Background(), []string{"frobnicate"}, envMap(nil), nil, &out, &errb); code != 2 {
		t.Errorf("unknown command exit %d, want 2", code)
	}
}

func TestHelpAndClientCommands(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"help"}, envMap(nil), nil, &out, &errb); code != 0 {
		t.Fatalf("help exit %d", code)
	}
	for _, want := range []string{"server ", "healthcheck", "reset-password", "login ", "logout",
		"clients list", "projects list", "invoices list", "invoices get", "invoices pdf", "payments list",
		"Examples:", "tinvoice invoices pdf ACME-2026-1 -o acme.pdf", "tinvoice help invoices list"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help is missing %q:\n%s", want, out.String())
		}
	}
	for _, c := range []struct {
		args []string
		code int
		out  string
		err  string
	}{
		{[]string{"--help"}, 0, "Client commands", ""},
		{[]string{"-h"}, 0, "Server commands", ""},
		{[]string{"help", "invoices", "list"}, 0, "--sort KEY", ""},
		{[]string{"help", "login"}, 0, "Settings → API tokens", ""},
		{[]string{"help", "reset-password"}, 0, "--password-stdin", ""},
		{[]string{"reset-password", "--help"}, 0, "docker exec", ""},
		{[]string{"serve", "-h"}, 0, "TINVOICE_ADDR", ""},
		{[]string{"invoices", "--help"}, 0, "tinvoice invoices pdf", ""},
		{[]string{"help", "nothing"}, 2, "", `no command "nothing"`},
		{[]string{"frobnicate", "x"}, 2, "", "Run \"tinvoice help\""},
	} {
		var o, e bytes.Buffer
		code := run(context.Background(), c.args, envMap(nil), nil, &o, &e)
		if code != c.code || !strings.Contains(o.String(), c.out) || !strings.Contains(e.String(), c.err) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", c.args, code, o.String(), e.String())
		}
	}
	// An unknown command gets a short pointer, not the whole help.
	var o, e bytes.Buffer
	run(context.Background(), []string{"frobnicate"}, envMap(nil), nil, &o, &e)
	if strings.Contains(e.String(), "Server commands") {
		t.Errorf("unknown command printed the whole help: %q", e.String())
	}
	// Client commands go to the CLI, which needs a server and token.
	errb.Reset()
	env := envMap(map[string]string{"HOME": t.TempDir(), "USERPROFILE": t.TempDir()})
	code := run(context.Background(), []string{"invoices", "list", "--url", "http://127.0.0.1:1"}, env, nil, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "no API token") {
		t.Errorf("invoices list: exit %d, stderr %q", code, errb.String())
	}
}

// "server" is the new name for "serve"; both still run the server.
func TestServerAlias(t *testing.T) {
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"server"}, envMap(map[string]string{"TZ": "Nowhere/Land"}), nil, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "TZ") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}

func TestServeRejectsBadConfig(t *testing.T) {
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"serve"}, envMap(map[string]string{"TZ": "Nowhere/Land"}), nil, &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "TZ") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}

func TestServeRefusesMissingDataDir(t *testing.T) {
	var out, errb bytes.Buffer
	env := envMap(map[string]string{
		"TINVOICE_ADDR":     "127.0.0.1:0",
		"TINVOICE_DATA_DIR": filepath.Join(t.TempDir(), "not-mounted"),
	})
	if code := run(context.Background(), nil, env, nil, &out, &errb); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(out.String(), "data directory not usable") {
		t.Errorf("log does not explain the failure: %s", out.String())
	}
}

// syncBuffer is a bytes.Buffer safe for the server goroutine to write while
// the test reads.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// End to end: serve on a free port, pass the healthcheck subcommand, then
// shut down cleanly when the context is cancelled (as SIGTERM would).
func TestServeHealthcheckShutdown(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	dataDir := t.TempDir()
	env := envMap(map[string]string{"TINVOICE_ADDR": addr, "TINVOICE_DATA_DIR": dataDir})

	ctx, cancel := context.WithCancel(context.Background())
	var logs syncBuffer
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"serve"}, env, nil, &logs, &logs) }()

	healthy := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		var errb bytes.Buffer
		if run(context.Background(), []string{"healthcheck"}, env, nil, &errb, &errb) == 0 {
			healthy = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !healthy {
		cancel()
		t.Fatalf("server never became healthy; logs:\n%s", logs.String())
	}

	if _, err := os.Stat(filepath.Join(dataDir, "tinvoice.db")); err != nil {
		t.Errorf("database not created: %v", err)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("serve exit %d; logs:\n%s", code, logs.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("server did not shut down")
	}
	for _, want := range []string{`"msg":"starting tinvoice"`, `"name":"0003_units.sql"`, `"msg":"stopped"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs missing %s:\n%s", want, logs.String())
		}
	}
}

func TestResetPassword(t *testing.T) {
	dataDir := t.TempDir()
	env := envMap(map[string]string{"TINVOICE_DATA_DIR": dataDir})
	ctx := context.Background()
	var out, errb bytes.Buffer

	// No account yet.
	code := run(ctx, []string{"reset-password", "--password-stdin"}, env, strings.NewReader("a long new password\n"), &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "no account exists yet") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}

	// Create the account and a session directly.
	db, err := store.Open(ctx, filepath.Join(dataDir, "tinvoice.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old, _ := auth.HashPassword("the old password", auth.DefaultParams)
	u, err := db.CreateUser(ctx, "me", old, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	db.CreateSession(ctx, []byte("tok"), u.ID, time.Now(), time.Now().Add(time.Hour))

	// Too short: refused, nothing changes.
	errb.Reset()
	code = run(ctx, []string{"reset-password", "--password-stdin"}, env, strings.NewReader("short\n"), &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "at least 12") {
		t.Fatalf("short password: exit %d, stderr %q", code, errb.String())
	}

	// No terminal and no --password-stdin: explains how to run it.
	errb.Reset()
	code = run(ctx, []string{"reset-password"}, env, strings.NewReader(""), &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "docker exec -it") {
		t.Fatalf("no tty: exit %d, stderr %q", code, errb.String())
	}

	out.Reset()
	code = run(ctx, []string{"reset-password", "--password-stdin"}, env, strings.NewReader("a long new password\r\n"), &out, &errb)
	if code != 0 || !strings.Contains(out.String(), "Password for me changed") {
		t.Fatalf("exit %d, out %q, err %q", code, out.String(), errb.String())
	}
	got, _ := db.TheUser(ctx)
	if auth.VerifyPassword("a long new password", got.PasswordHash) != nil {
		t.Error("new password does not verify (CRLF not trimmed?)")
	}
	if _, err := db.SessionByToken(ctx, []byte("tok"), time.Now()); err == nil {
		t.Error("session survived the reset")
	}
}
