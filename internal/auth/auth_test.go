package auth

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// Cheap parameters keep the tests fast; the format and logic are the same.
var testParams = Params{Memory: 1024, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}

func TestHashAndVerify(t *testing.T) {
	h, err := HashPassword("correct horse battery", testParams)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=1024,t=1,p=1$") {
		t.Errorf("unexpected hash format: %s", h)
	}
	if err := VerifyPassword("correct horse battery", h); err != nil {
		t.Errorf("correct password rejected: %v", err)
	}
	if err := VerifyPassword("correct horse batterY", h); !errors.Is(err, ErrMismatch) {
		t.Errorf("wrong password: got %v, want ErrMismatch", err)
	}
	h2, _ := HashPassword("correct horse battery", testParams)
	if h == h2 {
		t.Error("two hashes of the same password are identical: salt not random")
	}
}

func TestDefaultParamsFormat(t *testing.T) {
	h, err := HashPassword("correct horse battery", DefaultParams)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=1,p=4$") {
		t.Errorf("unexpected hash: %s", h)
	}
	if err := VerifyPassword("correct horse battery", h); err != nil {
		t.Error(err)
	}
}

func TestVerifyRejectsMalformedHashes(t *testing.T) {
	for _, h := range []string{
		"", "plaintext", "$bcrypt$x", "$argon2id$v=18$m=1,t=1,p=1$AAAA$AAAA",
		"$argon2id$v=19$m=x,t=1,p=1$AAAA$AAAA", "$argon2id$v=19$m=1024,t=1,p=1$!!$AAAA",
	} {
		if err := VerifyPassword("pw", h); err == nil || errors.Is(err, ErrMismatch) {
			t.Errorf("%q: got %v, want a format error", h, err)
		}
	}
}

func TestValidateNewPassword(t *testing.T) {
	for pw, ok := range map[string]bool{
		"short":                        false,
		"elevenchars":                  false,
		"twelve chars":                 true,
		"            ":                 false, // 12 spaces
		"ünïcødé-pässwörd":             true,
		strings.Repeat("a", 1025):      false,
		"correct horse battery staple": true,
	} {
		if err := ValidateNewPassword(pw); (err == nil) != ok {
			t.Errorf("%q: err=%v, want ok=%v", pw, err, ok)
		}
	}
}

func TestTokens(t *testing.T) {
	tok, hash, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 43 { // 32 bytes, base64url without padding
		t.Errorf("token length %d", len(tok))
	}
	if !bytes.Equal(hash, HashToken(tok)) {
		t.Error("HashToken disagrees with NewToken")
	}
	tok2, _, _ := NewToken()
	if tok == tok2 {
		t.Error("tokens repeat")
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func TestLimiterLocksOutAfterFiveFailures(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	l := NewLimiter()
	l.Now = c.now
	ip := "10.0.0.7"

	for i := 0; i < 4; i++ {
		l.Failure(ip)
		if ok, _ := l.Allow(ip); !ok {
			t.Fatalf("locked out after %d failures", i+1)
		}
	}
	l.Failure(ip) // fifth
	ok, wait := l.Allow(ip)
	if ok || wait != 15*time.Minute {
		t.Fatalf("after 5 failures: ok=%v wait=%v, want locked for 15m", ok, wait)
	}
	if ok, _ := l.Allow("10.0.0.8"); !ok {
		t.Error("another IP is locked out too")
	}

	c.advance(15 * time.Minute)
	if ok, _ := l.Allow(ip); !ok {
		t.Fatal("still locked after the lockout expired")
	}

	// The next lockout doubles: 30m, then 1h, 2h, 4h, capped at 4h.
	for _, want := range []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 4 * time.Hour} {
		for i := 0; i < 5; i++ {
			l.Failure(ip)
		}
		if _, wait := l.Allow(ip); wait != want {
			t.Fatalf("lockout %v, want %v", wait, want)
		}
		c.advance(want)
	}
}

func TestLimiterWindowForgetsOldFailures(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	l := NewLimiter()
	l.Now = c.now
	for i := 0; i < 4; i++ {
		l.Failure("ip")
	}
	c.advance(16 * time.Minute) // older failures leave the 15m window
	l.Failure("ip")
	if ok, _ := l.Allow("ip"); !ok {
		t.Fatal("locked out by failures outside the window")
	}
}

func TestLimiterSuccessResets(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	l := NewLimiter()
	l.Now = c.now
	for i := 0; i < 4; i++ {
		l.Failure("ip")
	}
	l.Success("ip")
	for i := 0; i < 4; i++ {
		l.Failure("ip")
	}
	if ok, _ := l.Allow("ip"); !ok {
		t.Fatal("success did not reset the failure count")
	}
}
