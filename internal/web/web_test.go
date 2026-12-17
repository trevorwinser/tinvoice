package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/auth"
	"github.com/trevorwinser/tinvoice/internal/store"
)

var cheapParams = auth.Params{Memory: 1024, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}

const goodPassword = "correct horse battery"

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type env struct {
	t       *testing.T
	srv     *httptest.Server
	db      *store.DB
	clock   *testClock
	dataDir string
	uploads string
	pdfs    string

	freshFormat string // the number format a new install starts with
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := store.Migrate(ctx, db.W, store.Migrations, store.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	// Most tests were written against the pre-1.0 default format; new
	// installs start with {CLIENT}-{YYYY}-{SEQ} (TestFreshInstallNumbersPerClient).
	var freshFormat string
	if err := db.R.QueryRowContext(ctx, `SELECT number_format FROM settings`).Scan(&freshFormat); err != nil {
		t.Fatal(err)
	}
	if _, err := db.W.ExecContext(ctx, `UPDATE settings SET number_format = 'INV-{YYYY}-{SEQ:3}'`); err != nil {
		t.Fatal(err)
	}
	clock := &testClock{t: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	lim := auth.NewLimiter()
	lim.Now = clock.Now
	dataDir := t.TempDir()
	uploads, pdfs := filepath.Join(dataDir, "uploads"), filepath.Join(dataDir, "pdfs")
	os.Mkdir(uploads, 0o755)
	os.Mkdir(pdfs, 0o755)
	h := New(Deps{
		Store: db, Version: "v-test", SessionTTL: 24 * time.Hour,
		Limiter: lim, PasswordParams: cheapParams, Now: clock.Now,
		DataDir: dataDir, UploadsDir: uploads, PDFsDir: pdfs,
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &env{t: t, srv: srv, db: db, freshFormat: freshFormat, clock: clock, uploads: uploads, pdfs: pdfs, dataDir: dataDir}
}

// browser is a client with its own cookie jar that doesn't follow redirects.
type browser struct {
	e *env
	c *http.Client
}

func (e *env) browser() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{e: e, c: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type resp struct {
	status   int
	location string
	body     string
	header   http.Header
}

func (b *browser) do(req *http.Request) resp {
	b.e.t.Helper()
	r, err := b.c.Do(req)
	if err != nil {
		b.e.t.Fatal(err)
	}
	defer r.Body.Close()
	body, _ := io.ReadAll(r.Body)
	return resp{r.StatusCode, r.Header.Get("Location"), string(body), r.Header}
}

func (b *browser) get(path string) resp {
	req, _ := http.NewRequest(http.MethodGet, b.e.srv.URL+path, nil)
	return b.do(req)
}

func (b *browser) post(path string, form url.Values, headers ...string) resp {
	req, _ := http.NewRequest(http.MethodPost, b.e.srv.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	return b.do(req)
}

func (b *browser) setup(username, password string) resp {
	return b.post("/setup", url.Values{"username": {username}, "password": {password}, "confirm": {password}})
}

func (b *browser) login(username, password, next string) resp {
	return b.post("/login", url.Values{"username": {username}, "password": {password}, "next": {next}})
}

func expect(t *testing.T, r resp, status int, location string) {
	t.Helper()
	if r.status != status || (location != "" && r.location != location) {
		t.Fatalf("got %d Location=%q, want %d Location=%q\n%s", r.status, r.location, status, location, r.body)
	}
}

func contains(t *testing.T, r resp, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(r.body, s) {
			t.Errorf("body does not contain %q", s)
		}
	}
}

// ---------- tests ----------

func TestHealthz(t *testing.T) {
	e := newEnv(t)
	r := e.browser().get("/healthz")
	if r.status != 200 || strings.TrimSpace(r.body) != "ok" {
		t.Fatalf("got %d %q", r.status, r.body)
	}
	e.db.Close()
	if r := e.browser().get("/healthz"); r.status != http.StatusServiceUnavailable {
		t.Fatalf("with the database closed: %d, want 503", r.status)
	}
}

func TestSetupFlow(t *testing.T) {
	e := newEnv(t)
	b := e.browser()

	// Before setup, every page leads to /setup.
	expect(t, b.get("/"), 303, "/setup")
	expect(t, b.get("/login"), 303, "/setup")
	expect(t, b.get("/settings/account"), 303, "/setup")

	r := b.get("/setup")
	expect(t, r, 200, "")
	contains(t, r, "Create your account")

	// Validation: short password, mismatch, bad username — the username is kept.
	r = b.post("/setup", url.Values{"username": {"me"}, "password": {"short"}, "confirm": {"short"}})
	expect(t, r, 422, "")
	contains(t, r, "at least 12 characters", `value="me"`)
	r = b.post("/setup", url.Values{"username": {"me"}, "password": {goodPassword}, "confirm": {goodPassword + "x"}})
	expect(t, r, 422, "")
	contains(t, r, "don&#39;t match")
	r = b.post("/setup", url.Values{"username": {"two words"}, "password": {goodPassword}, "confirm": {goodPassword}})
	expect(t, r, 422, "")
	contains(t, r, "can&#39;t contain spaces")

	// Success signs you in.
	expect(t, b.setup("me", goodPassword), 303, "/?done=welcome")
	r = b.get("/?done=welcome")
	expect(t, r, 200, "")
	contains(t, r, "Welcome, me", "Your account is ready.", "Sign out", "tinvoice v-test")

	// Setup is gone afterwards, even for a new visitor.
	expect(t, e.browser().get("/setup"), 404, "")
	r = e.browser().setup("intruder", goodPassword)
	expect(t, r, 404, "")
	if u, _ := e.db.TheUser(context.Background()); u.Username != "me" {
		t.Fatalf("account is %q", u.Username)
	}
}

func TestLoginLogout(t *testing.T) {
	e := newEnv(t)
	e.browser().setup("me", goodPassword)
	b := e.browser()

	// Signed out: protected pages redirect to login and remember where you were.
	expect(t, b.get("/"), 303, "/login")
	expect(t, b.get("/settings/account"), 303, "/login?next=%2Fsettings%2Faccount")
	expect(t, b.post("/settings/account/password", url.Values{}), 303, "/login")

	r := b.login("me", "wrong password!", "")
	expect(t, r, 401, "")
	contains(t, r, "Incorrect username or password.", `value="me"`)
	expect(t, b.login("nobody", goodPassword, ""), 401, "")

	expect(t, b.login("me", goodPassword, "/settings/account"), 303, "/settings/account")
	r = b.get("/settings/account")
	expect(t, r, 200, "")
	contains(t, r, "Change password", "2026-12-15")

	// Already signed in: /login bounces to the app.
	expect(t, b.get("/login"), 303, "/")

	expect(t, b.post("/logout", nil), 303, "/login?done=signedout")
	expect(t, b.get("/"), 303, "/login")
	contains(t, b.get("/login?done=signedout"), "You&#39;ve signed out.")
}

func TestLoginRejectsOpenRedirect(t *testing.T) {
	e := newEnv(t)
	e.browser().setup("me", goodPassword)
	for _, next := range []string{"//evil.example/x", "/\\evil.example", "https://evil.example", "javascript:alert(1)", ""} {
		expect(t, e.browser().login("me", goodPassword, next), 303, "/")
	}
}

func TestLoginLockout(t *testing.T) {
	e := newEnv(t)
	e.browser().setup("me", goodPassword)
	b := e.browser()
	for i := 0; i < 5; i++ {
		expect(t, b.login("me", "wrong password!", ""), 401, "")
	}
	// Locked: even the right password is refused.
	r := b.login("me", goodPassword, "")
	expect(t, r, 429, "")
	contains(t, r, "Too many failed sign-in attempts. Try again in 15 minutes.")
	if r.header.Get("Retry-After") != "900" {
		t.Errorf("Retry-After = %q", r.header.Get("Retry-After"))
	}

	e.clock.Advance(15 * time.Minute)
	expect(t, b.login("me", goodPassword, ""), 303, "/")
}

func TestCrossOriginPostRejected(t *testing.T) {
	e := newEnv(t)
	e.browser().setup("me", goodPassword)
	b := e.browser()
	r := b.post("/login", url.Values{"username": {"me"}, "password": {goodPassword}},
		"Sec-Fetch-Site", "cross-site", "Origin", "https://evil.example")
	expect(t, r, 403, "")
	contains(t, r, "submitted from another website")

	// Same-origin browser requests are fine.
	expect(t, b.post("/login", url.Values{"username": {"me"}, "password": {goodPassword}},
		"Sec-Fetch-Site", "same-origin"), 303, "/")
}

func TestChangePassword(t *testing.T) {
	e := newEnv(t)
	a := e.browser()
	a.setup("me", goodPassword)
	other := e.browser()
	expect(t, other.login("me", goodPassword, ""), 303, "/")

	newPw := "a brand new passphrase"
	r := a.post("/settings/account/password", url.Values{"current": {"nope"}, "password": {newPw}, "confirm": {newPw}})
	expect(t, r, 422, "")
	contains(t, r, "That isn&#39;t your current password.")

	expect(t, a.post("/settings/account/password",
		url.Values{"current": {goodPassword}, "password": {newPw}, "confirm": {newPw}}),
		303, "/settings/account?done=password")
	contains(t, a.get("/settings/account?done=password"), "Password changed.")

	// The other browser was signed out; the old password no longer works.
	expect(t, other.get("/"), 303, "/login")
	expect(t, e.browser().login("me", goodPassword, ""), 401, "")
	expect(t, e.browser().login("me", newPw, ""), 303, "/")
}

func TestSlidingSessionExpiry(t *testing.T) {
	e := newEnv(t) // 24h sessions
	b := e.browser()
	b.setup("me", goodPassword)

	e.clock.Advance(13 * time.Hour) // past half the lifetime: extended
	if r := b.get("/"); r.status != 200 || !strings.Contains(r.header.Get("Set-Cookie"), "tinvoice_session=") {
		t.Fatalf("not extended: %d, Set-Cookie %q", r.status, r.header.Get("Set-Cookie"))
	}
	e.clock.Advance(20 * time.Hour) // 33h after login, but only 20h after extension
	expect(t, b.get("/"), 200, "")
	e.clock.Advance(25 * time.Hour) // idle past the lifetime
	expect(t, b.get("/"), 303, "/login")
}

func TestCookieFlags(t *testing.T) {
	e := newEnv(t)
	r := e.browser().setup("me", goodPassword)
	c := r.header.Get("Set-Cookie")
	for _, want := range []string{"tinvoice_session=", "HttpOnly", "SameSite=Lax", "Path=/", "Max-Age=86400"} {
		if !strings.Contains(c, want) {
			t.Errorf("cookie %q lacks %s", c, want)
		}
	}
	if strings.Contains(c, "Secure") {
		t.Error("Secure set although SecureCookie is false")
	}
}

func TestSecurityHeadersAndAssets(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	r := b.get("/setup")
	for h, want := range map[string]string{
		"Content-Security-Policy": "script-src 'self'",
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "same-origin",
		"X-Frame-Options":         "DENY",
		"Cache-Control":           "no-store",
	} {
		if !strings.Contains(r.header.Get(h), want) {
			t.Errorf("%s = %q, want it to contain %q", h, r.header.Get(h), want)
		}
	}
	if r.header.Get("X-Request-Id") == "" {
		t.Error("no X-Request-Id")
	}

	href := regexp.MustCompile(`href="(/static/app\.css\?v=[0-9a-f]{12})"`).FindStringSubmatch(r.body)
	if href == nil {
		t.Fatalf("no hashed stylesheet link in page")
	}
	css := b.get(href[1])
	if css.status != 200 || !strings.Contains(css.header.Get("Cache-Control"), "immutable") ||
		!strings.HasPrefix(css.header.Get("Content-Type"), "text/css") {
		t.Errorf("stylesheet: %d %q %q", css.status, css.header.Get("Cache-Control"), css.header.Get("Content-Type"))
	}
	if stale := b.get("/static/app.css?v=old"); stale.header.Get("Cache-Control") != "no-cache" {
		t.Errorf("stale version cached: %q", stale.header.Get("Cache-Control"))
	}
}

func TestNotFoundPage(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	b.setup("me", goodPassword)
	r := b.get("/no-such-page")
	expect(t, r, 404, "")
	contains(t, r, "Page not found")
}

func TestRecoverPanics(t *testing.T) {
	e := newEnv(t)
	s := &server{Deps: Deps{Store: e.db, Logger: nil}}
	s.Deps.Logger = discardLogger()
	s.pages = s.parsePages()
	s.assets = hashAssets()
	h := s.recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "Something went wrong") {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }
