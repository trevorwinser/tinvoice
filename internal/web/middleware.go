package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"github.com/trevorwinser/tinvoice/internal/auth"
	"github.com/trevorwinser/tinvoice/internal/store"
)

type ctxKey int

const (
	keyRequestID ctxKey = iota
	keySession
)

func requestID(r *http.Request) string {
	id, _ := r.Context().Value(keyRequestID).(string)
	return id
}

func sessionFrom(r *http.Request) (store.Session, bool) {
	s, ok := r.Context().Value(keySession).(store.Session)
	return s, ok
}

// ---------- recover ----------

func (s *server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.Logger.Error("panic", "err", fmt.Sprint(v), "path", r.URL.Path,
					"request_id", requestID(r), "stack", string(debug.Stack()))
				s.errorPage(w, r, http.StatusInternalServerError, "Something went wrong",
					"tinvoice hit an unexpected error. Details are in the app's logs.")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// ---------- request id + access log ----------

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (s *server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 8)
		rand.Read(b)
		id := hex.EncodeToString(b)
		w.Header().Set("X-Request-Id", id)
		r = r.WithContext(context.WithValue(r.Context(), keyRequestID, id))

		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)

		level := slog.LevelInfo
		if r.URL.Path == "/healthz" || strings.HasPrefix(r.URL.Path, "/static/") {
			level = slog.LevelDebug // every 30 s from the health check; not worth a line
		}
		s.Logger.Log(r.Context(), level, "request",
			"method", r.Method, "path", r.URL.Path, "status", rec.status, "bytes", rec.bytes,
			"duration_ms", time.Since(start).Milliseconds(), "request_id", id)
	})
}

// ---------- security headers ----------

const csp = "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; " +
	"frame-ancestors 'none'; base-uri 'none'; form-action 'self' https://mail.google.com https://accounts.google.com"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		// Pages hold invoice and client data: never store them in a cache.
		// The static handler overrides this for assets.
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// ---------- sessions ----------

const sessionCookie = "tinvoice_session"

// loadSession puts the signed-in session (if any) in the request context and
// slides its expiry forward once it's past half its lifetime.
func (s *server) loadSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err != nil || c.Value == "" {
			next.ServeHTTP(w, r)
			return
		}
		now := s.Now()
		sess, err := s.Store.SessionByToken(r.Context(), auth.HashToken(c.Value), now)
		switch {
		case errors.Is(err, store.ErrNotFound):
			s.clearSessionCookie(w) // expired or logged out elsewhere
			next.ServeHTTP(w, r)
			return
		case err != nil:
			s.serverError(w, r, err)
			return
		}
		if sess.ExpiresAt.Sub(now) < s.SessionTTL/2 {
			expires := now.Add(s.SessionTTL)
			if err := s.Store.ExtendSession(r.Context(), sess.TokenHash, expires); err != nil {
				s.Logger.Warn("extend session", "err", err)
			} else {
				sess.ExpiresAt = expires
				s.setSessionCookie(w, c.Value)
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keySession, sess)))
	})
}

func (s *server) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(s.SessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   s.SecureCookie,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.SecureCookie, SameSite: http.SameSiteLaxMode,
	})
}

// authed wraps a handler that needs a signed-in user. Signed-out GETs are
// sent to the login page and come back afterwards.
func (s *server) authed(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := sessionFrom(r); ok {
			h(w, r)
			return
		}
		target := "/login"
		if r.Method == http.MethodGet && r.URL.Path != "/" {
			target += "?next=" + url.QueryEscape(r.URL.RequestURI())
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	})
}

// setupGuard sends every request to /setup until the account exists, and
// hides /setup afterwards.
func (s *server) setupGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/healthz" || strings.HasPrefix(p, "/static/") {
			next.ServeHTTP(w, r)
			return
		}
		has, err := s.userExists(r.Context())
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		switch {
		case !has && p != "/setup":
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
		case has && p == "/setup":
			s.notFound(w, r)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func (s *server) userExists(ctx context.Context) (bool, error) {
	if s.hasUser.Load() {
		return true, nil
	}
	has, err := s.Store.HasUser(ctx)
	if has {
		s.hasUser.Store(true)
	}
	return has, err
}
