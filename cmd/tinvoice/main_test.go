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
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestVersionAndUnknownCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"version"}, envMap(nil), &out, &errb); code != 0 {
		t.Fatalf("version exit %d", code)
	}
	if !strings.Contains(out.String(), "tinvoice dev") {
		t.Errorf("version output %q", out.String())
	}
	if code := run(context.Background(), []string{"frobnicate"}, envMap(nil), &out, &errb); code != 2 {
		t.Errorf("unknown command exit %d, want 2", code)
	}
}

func TestServeRejectsBadConfig(t *testing.T) {
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"serve"}, envMap(map[string]string{"TZ": "Nowhere/Land"}), &out, &errb)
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
	if code := run(context.Background(), nil, env, &out, &errb); code != 1 {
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
	go func() { done <- run(ctx, []string{"serve"}, env, &logs, &logs) }()

	healthy := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		var errb bytes.Buffer
		if run(context.Background(), []string{"healthcheck"}, env, &errb, &errb) == 0 {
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
	for _, want := range []string{`"msg":"starting tinvoice"`, `"migrations_applied":1`, `"msg":"stopped"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs missing %s:\n%s", want, logs.String())
		}
	}
}
