// Package web is tinvoice's HTTP layer: routes, middleware and handlers.
package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/trevorwinser/tinvoice/internal/auth"
	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Deps are the server's dependencies.
type Deps struct {
	Store          *store.DB
	Logger         *slog.Logger
	Version        string
	SecureCookie   bool
	SessionTTL     time.Duration
	Location       *time.Location
	DataDir        string // shown on Settings → About
	UploadsDir     string // where the logo is stored
	PDFsDir        string // finalized invoices' PDFs
	Limiter        *auth.Limiter
	PasswordParams auth.Params
	Now            func() time.Time
}

type server struct {
	Deps
	pages   map[string]*template.Template
	assets  map[string]string // file name → content hash
	hasUser atomic.Bool       // once true, stays true (the account can't be deleted)
}

// New returns the application's HTTP handler.
func New(d Deps) http.Handler {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Location == nil {
		d.Location = time.UTC
	}
	if d.SessionTTL == 0 {
		d.SessionTTL = 720 * time.Hour
	}
	if d.Limiter == nil {
		d.Limiter = auth.NewLimiter()
	}
	if d.PasswordParams == (auth.Params{}) {
		d.PasswordParams = auth.DefaultParams
	}
	s := &server{Deps: d, assets: hashAssets()}
	s.pages = s.parsePages()
	return s.routes()
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()

	// Public.
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.Handle("GET /static/", s.static())
	mux.HandleFunc("GET /setup", s.setupForm)
	mux.HandleFunc("POST /setup", s.setupSubmit)
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.loginSubmit)
	mux.HandleFunc("POST /logout", s.logout)

	// Signed in.
	mux.Handle("GET /{$}", s.authed(s.home))
	mux.Handle("GET /settings", s.authed(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/settings/business", http.StatusSeeOther)
	}))
	mux.Handle("GET /settings/business", s.authed(s.businessPage))
	mux.Handle("POST /settings/business", s.authed(s.saveBusiness))
	mux.Handle("GET /settings/logo", s.authed(s.serveLogo))
	mux.Handle("POST /settings/logo", s.authed(s.uploadLogo))
	mux.Handle("POST /settings/logo/delete", s.authed(s.deleteLogo))
	mux.Handle("GET /settings/invoicing", s.authed(s.invoicingPage))
	mux.Handle("POST /settings/invoicing", s.authed(s.saveInvoicing))
	mux.Handle("GET /settings/email", s.authed(s.emailPage))
	mux.Handle("POST /settings/email", s.authed(s.saveEmail))
	mux.Handle("GET /settings/about", s.authed(s.aboutPage))
	mux.Handle("GET /settings/data", s.authed(s.dataPage))
	mux.Handle("GET /settings/backup", s.authed(s.backupDownload))
	mux.Handle("GET /export/invoices.csv", s.authed(s.exportInvoices))
	mux.Handle("GET /export/payments.csv", s.authed(s.exportPayments))
	mux.Handle("GET /settings/account", s.authed(s.accountPage))
	mux.Handle("GET /help", s.authed(s.helpPage("help")))
	mux.Handle("GET /help/acceptance", s.authed(s.helpPage("acceptance")))
	mux.Handle("POST /settings/account/password", s.authed(s.changePassword))
	mux.Handle("GET /settings/tokens", s.authed(s.tokensPage))
	mux.Handle("POST /settings/tokens", s.authed(s.tokenCreate))
	mux.Handle("POST /settings/tokens/{id}/revoke", s.authed(s.tokenRevoke))

	mux.Handle("GET /clients", s.authed(s.clientsList))
	mux.Handle("GET /clients/new", s.authed(s.clientNew))
	mux.Handle("POST /clients", s.authed(s.clientCreate))
	mux.Handle("GET /clients/{id}", s.authed(s.clientShow))
	mux.Handle("GET /clients/{id}/edit", s.authed(s.clientEdit))
	mux.Handle("POST /clients/{id}", s.authed(s.clientUpdate))
	mux.Handle("POST /clients/{id}/archive", s.authed(s.clientArchive))
	mux.Handle("GET /clients/{id}/projects/new", s.authed(s.projectNew))
	mux.Handle("POST /clients/{id}/projects", s.authed(s.projectCreate))
	mux.Handle("GET /projects/{id}/edit", s.authed(s.projectEdit))
	mux.Handle("POST /projects/{id}", s.authed(s.projectUpdate))
	mux.Handle("POST /projects/{id}/archive", s.authed(s.projectArchive))

	mux.Handle("GET /invoices", s.authed(s.invoicesList))
	mux.Handle("GET /invoices/new", s.authed(s.invoiceNew))
	mux.Handle("POST /invoices", s.authed(s.invoiceCreate))
	mux.Handle("GET /invoices/{id}", s.authed(s.invoiceShow))
	mux.Handle("GET /invoices/{id}/edit", s.authed(s.invoiceEdit))
	mux.Handle("POST /invoices/{id}", s.authed(s.invoiceUpdate))
	mux.Handle("POST /invoices/{id}/delete", s.authed(s.invoiceDelete))
	mux.Handle("POST /invoices/{id}/duplicate", s.authed(s.invoiceDuplicate))
	mux.Handle("GET /invoices/{id}/pdf", s.authed(s.invoicePDF))
	mux.Handle("GET /invoices/{id}/finalize", s.authed(s.finalizeConfirm))
	mux.Handle("POST /invoices/{id}/finalize", s.authed(s.invoiceFinalize))
	mux.Handle("POST /invoices/{id}/void", s.authed(s.invoiceVoid))
	mux.Handle("POST /invoices/{id}/payments", s.authed(s.paymentAdd))
	mux.Handle("POST /payments/{id}/delete", s.authed(s.paymentDelete))
	mux.Handle("POST /invoices/{id}/send/compose", s.authed(s.sendCompose))
	mux.Handle("POST /invoices/{id}/send/confirm", s.authed(s.sendConfirm))

	mux.HandleFunc("/", s.notFound)

	csrf := http.NewCrossOriginProtection()
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Logger.Warn("cross-origin request rejected", "method", r.Method, "path", r.URL.Path,
			"origin", r.Header.Get("Origin"), "sec_fetch_site", r.Header.Get("Sec-Fetch-Site"))
		s.errorPage(w, r, http.StatusForbidden, "Request blocked",
			"This form was submitted from another website, so tinvoice refused it.")
	}))

	// Outermost first: recover → log → headers → then either the API
	// (bearer tokens only) or the app: CSRF → session → setup guard.
	var app http.Handler = mux
	app = s.setupGuard(app)
	app = s.loadSession(app)
	app = csrf.Handler(app)

	top := http.NewServeMux()
	top.Handle("/api/", s.apiRoutes())
	top.Handle("/", app)

	var h http.Handler = top
	h = securityHeaders(h)
	h = s.logRequests(h)
	h = s.recoverPanics(h)
	return h
}

// ---------- rendering ----------

// view is the data every page template receives.
type view struct {
	User    *store.User
	Version string
	Nav     string
	Section string // settings sub-page
	Flash   string
	Form    map[string]string
	Errors  map[string]string
	Data    any
}

func (s *server) parsePages() map[string]*template.Template {
	funcs := template.FuncMap{
		"asset":      s.assetURL,
		"date":       func(t time.Time) string { return t.In(s.Location).Format("2006-01-02") },
		"currencies": money.Currencies,
		"terms":      func(days *int) string { return netTerms(*days) },
		"money":      money.Format,
		"currency":   func(code string) money.Currency { c, _ := money.Lookup(code); return c },
		"amountIn": func(m money.Minor, code string) string {
			c, ok := money.Lookup(code)
			if !ok {
				return money.Plain(m, money.Currency{Exponent: 2}) + " " + code
			}
			return money.Format(m, c)
		},
		"input":          money.Input,
		"qty":            money.FormatQuantity,
		"pct":            money.FormatPercent,
		"add":            func(a, b int) int { return a + b },
		"join":           strings.Join,
		"list":           func(v ...string) []string { return v },
		"exampleCode":    func() string { return exampleCode },
		"exampleProject": func() string { return exampleProject },
		// datetime shows a moment as local YYYY-MM-DD HH:MM (PRD §11.2).
		"datetime": func(t time.Time) string { return t.In(s.Location).Format("2006-01-02 15:04") },
	}
	files, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		panic(err)
	}
	pages := map[string]*template.Template{}
	for _, f := range files {
		name := strings.TrimSuffix(path.Base(f), ".html")
		if name == "layout" {
			continue
		}
		pages[name] = template.Must(template.New(name).Funcs(funcs).
			ParseFS(templateFS, "templates/layout.html", f))
	}
	return pages
}

// render executes a page into a buffer first, so a template error becomes a
// clean 500 instead of a half-written page.
func (s *server) render(w http.ResponseWriter, r *http.Request, status int, page string, v view) {
	t, ok := s.pages[page]
	if !ok {
		panic("unknown page " + page)
	}
	if v.User == nil {
		if sess, ok := sessionFrom(r); ok {
			v.User = &sess.User
		}
	}
	v.Version = s.Version
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", v); err != nil {
		s.Logger.Error("render page", "page", page, "err", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
}

type errorData struct{ Title, Message string }

func (s *server) errorPage(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	s.render(w, r, status, "error", view{Data: errorData{title, message}})
}

func (s *server) notFound(w http.ResponseWriter, r *http.Request) {
	s.errorPage(w, r, http.StatusNotFound, "Page not found", "There's nothing at this address.")
}

func (s *server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	s.Logger.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err, "request_id", requestID(r))
	s.errorPage(w, r, http.StatusInternalServerError, "Something went wrong",
		"tinvoice hit an unexpected error. Details are in the app's logs.")
}

// ---------- static assets ----------

func hashAssets() map[string]string {
	sub, _ := fs.Sub(staticFS, "static")
	out := map[string]string{}
	fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(sub, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[p] = hex.EncodeToString(sum[:])[:12]
		return nil
	})
	return out
}

// assetURL returns a cache-busting URL: the content hash changes whenever the
// file does, so browsers can cache each version forever.
func (s *server) assetURL(name string) (string, error) {
	h, ok := s.assets[name]
	if !ok {
		return "", fmt.Errorf("unknown asset %q", name)
	}
	return "/static/" + name + "?v=" + h, nil
}

func (s *server) static() http.Handler {
	sub, _ := fs.Sub(staticFS, "static")
	files := http.StripPrefix("/static/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/static/")
		if v := r.URL.Query().Get("v"); v != "" && v == s.assets[name] {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}

// ---------- health ----------

// healthz answers the container health check: 200 "ok" when the database
// responds, 503 otherwise. It needs no authentication.
func (s *server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err := s.Store.Ping(r.Context()); err != nil {
		s.Logger.Error("health check failed", "err", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("database unavailable\n"))
		return
	}
	w.Write([]byte("ok\n"))
}

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d, err := s.Store.GetDashboard(r.Context(), s.today(), st.DefaultCurrency)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "home", view{Nav: "dashboard", Flash: flash(r), Data: d})
}

// helpPage serves one of the static help pages: the user guide or the
// customer acceptance criteria.
func (s *server) helpPage(page string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusOK, page, view{Nav: "help"})
	}
}
