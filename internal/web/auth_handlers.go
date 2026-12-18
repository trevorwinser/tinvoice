package web

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/trevorwinser/tinvoice/internal/auth"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// flash returns a one-off message selected by the ?done= query parameter.
// Using fixed keys (not free text) means a crafted link can't put arbitrary
// text on the page.
func flash(r *http.Request) string {
	switch r.URL.Query().Get("done") {
	case "welcome":
		return "Your account is ready."
	case "password":
		return "Password changed. Any other signed-in browsers were signed out."
	case "signedout":
		return "You've signed out."
	case "saved":
		return "Saved."
	case "logo":
		return "Logo updated."
	case "logoremoved":
		return "Logo removed."
	case "created":
		return "Client added."
	case "archived":
		return "Client archived. It's hidden from lists and pickers, and its invoices are kept."
	case "restored":
		return "Client restored."
	case "projectadded":
		return "Project added."
	case "projectsaved":
		return "Project saved."
	case "projectarchived":
		return "Project archived. It's no longer offered for new invoices; its invoices are kept."
	case "projectrestored":
		return "Project restored."
	case "tokenrevoked":
		return "Token revoked. Anything using it can no longer read your data."
	case "deleted":
		return "Draft deleted."
	case "finalized":
		return "Finalized. The invoice has its number and is locked; its PDF is saved."
	case "sent":
		return "Marked as sent."
	case "voided":
		return "Invoice voided. It keeps its number and stays in your records."
	case "paid":
		return "Payment recorded."
	case "unpaid":
		return "Payment deleted."
	case "duplicated":
		return "Copied into a new draft dated today. Check it over, then save."
	}
	return ""
}

// ---------- setup ----------

func (s *server) setupForm(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "setup", view{})
}

func (s *server) setupSubmit(w http.ResponseWriter, r *http.Request) {
	username := strings.TrimSpace(r.PostFormValue("username"))
	password := r.PostFormValue("password")
	errs := map[string]string{}
	if msg := validateUsername(username); msg != "" {
		errs["username"] = msg
	}
	if err := auth.ValidateNewPassword(password); err != nil {
		errs["password"] = "Password " + err.Error() + "."
	} else if r.PostFormValue("confirm") != password {
		errs["confirm"] = "The passwords don't match."
	}
	if len(errs) > 0 {
		s.render(w, r, http.StatusUnprocessableEntity, "setup",
			view{Form: map[string]string{"username": username}, Errors: errs})
		return
	}

	hash, err := auth.HashPassword(password, s.PasswordParams)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	user, err := s.Store.CreateUser(r.Context(), username, hash, s.Now())
	if errors.Is(err, store.ErrUserExists) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.hasUser.Store(true)
	s.Logger.Info("account created", "username", username)
	if err := s.startSession(w, r, user.ID); err != nil {
		s.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, "/?done=welcome", http.StatusSeeOther)
}

func validateUsername(u string) string {
	switch {
	case u == "":
		return "Enter a username."
	case utf8.RuneCountInString(u) > 64:
		return "Use at most 64 characters."
	case strings.IndexFunc(u, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return "Usernames can't contain spaces."
	}
	return ""
}

// ---------- login / logout ----------

func (s *server) loginForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := sessionFrom(r); ok {
		http.Redirect(w, r, safeNext(r.URL.Query().Get("next")), http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusOK, "login", view{
		Form:  map[string]string{"next": r.URL.Query().Get("next")},
		Flash: flash(r),
	})
}

// dummyHash is verified against when the username doesn't exist, so a wrong
// username takes as long as a wrong password and doesn't reveal which it was.
var dummyHash, _ = auth.HashPassword("tinvoice-dummy-password", auth.DefaultParams)

func (s *server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	username := strings.TrimSpace(r.PostFormValue("username"))
	next := r.PostFormValue("next")
	form := map[string]string{"username": username, "next": next}
	ip := clientIP(r)

	if ok, wait := s.Limiter.Allow(ip); !ok {
		s.Logger.Warn("login refused: locked out", "ip", ip, "retry_after", wait.Round(time.Second).String())
		w.Header().Set("Retry-After", fmt.Sprint(int(math.Ceil(wait.Seconds()))))
		s.render(w, r, http.StatusTooManyRequests, "login", view{Form: form, Errors: map[string]string{
			"form": fmt.Sprintf("Too many failed sign-in attempts. Try again in %s.", humanWait(wait)),
		}})
		return
	}

	user, err := s.Store.UserByUsername(r.Context(), username)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.serverError(w, r, err)
		return
	}
	hash := user.PasswordHash
	if err != nil {
		hash = dummyHash
	}
	if verr := auth.VerifyPassword(r.PostFormValue("password"), hash); err != nil || verr != nil {
		s.Limiter.Failure(ip)
		s.Logger.Warn("login failed", "ip", ip, "username", username)
		s.render(w, r, http.StatusUnauthorized, "login", view{Form: form, Errors: map[string]string{
			"form": "Incorrect username or password.",
		}})
		return
	}

	s.Limiter.Success(ip)
	if err := s.startSession(w, r, user.ID); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.Logger.Info("signed in", "ip", ip, "username", username)
	http.Redirect(w, r, safeNext(next), http.StatusSeeOther)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if sess, ok := sessionFrom(r); ok {
		if err := s.Store.DeleteSession(r.Context(), sess.TokenHash); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	s.clearSessionCookie(w)
	http.Redirect(w, r, "/login?done=signedout", http.StatusSeeOther)
}

func (s *server) startSession(w http.ResponseWriter, r *http.Request, userID int64) error {
	token, hash, err := auth.NewToken()
	if err != nil {
		return err
	}
	now := s.Now()
	if err := s.Store.CreateSession(r.Context(), hash, userID, now, now.Add(s.SessionTTL)); err != nil {
		return err
	}
	s.setSessionCookie(w, token)
	return nil
}

// safeNext only allows redirects to a path on this site: "/x" but not
// "//evil.example" or "/\evil.example", which browsers treat as other hosts.
func safeNext(next string) string {
	if next == "" || next[0] != '/' || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	return next
}

// clientIP is the connection's address. X-Forwarded-For is deliberately
// ignored: it's trivially forged, and behind a proxy every login simply
// shares one throttle, which is acceptable for a single-user app.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func humanWait(d time.Duration) string {
	m := int(math.Ceil(d.Minutes()))
	if m <= 1 {
		return "a minute"
	}
	if m < 120 {
		return fmt.Sprintf("%d minutes", m)
	}
	return fmt.Sprintf("%d hours", int(math.Ceil(float64(m)/60)))
}

// ---------- account settings ----------

func (s *server) accountPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "settings_account", view{Nav: "settings", Section: "account", Flash: flash(r)})
}

func (s *server) changePassword(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r)
	current := r.PostFormValue("current")
	password := r.PostFormValue("password")
	errs := map[string]string{}

	if err := auth.VerifyPassword(current, sess.User.PasswordHash); err != nil {
		errs["current"] = "That isn't your current password."
	}
	if err := auth.ValidateNewPassword(password); err != nil {
		errs["password"] = "Password " + err.Error() + "."
	} else if r.PostFormValue("confirm") != password {
		errs["confirm"] = "The passwords don't match."
	}
	if len(errs) > 0 {
		s.render(w, r, http.StatusUnprocessableEntity, "settings_account", view{Nav: "settings", Section: "account", Errors: errs})
		return
	}

	hash, err := auth.HashPassword(password, s.PasswordParams)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if err := s.Store.SetPassword(r.Context(), sess.User.ID, hash, sess.TokenHash); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.Logger.Info("password changed", "username", sess.User.Username)
	savedRedirect(w, r, "/settings/account", "password")
}
