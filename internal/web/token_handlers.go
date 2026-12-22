package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/trevorwinser/tinvoice/internal/auth"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// Settings → API tokens (issue #22): create a token (shown once) and revoke.

// tokenExpiries are the choices offered, the first being the default.
var tokenExpiries = []struct {
	Key, Label string
	Days       int // 0 = never
}{
	{"365", "1 year", 365},
	{"90", "90 days", 90},
	{"30", "30 days", 30},
	{"never", "Never", 0},
}

// tokenScopes are the access choices, the first being the default.
var tokenScopes = []struct{ Key, Label string }{
	{store.ScopeRead, "Read only"},
	{store.ScopeWrite, "Read and write (imports, new clients, drafts and payments)"},
}

const maxTokenName = 100

type tokensData struct {
	Tokens   []tokenRow
	Expiries []struct {
		Key, Label string
		Days       int
	}
	Scopes   []struct{ Key, Label string }
	NewToken string // the token just created, shown once
	NewName  string
	BaseURL  string // this server, for the CLI example
}

type tokenRow struct {
	store.APIToken
	State string // "Active", "Expired" or "Revoked"
}

func (s *server) tokensData(r *http.Request) (tokensData, error) {
	ts, err := s.Store.ListAPITokens(r.Context())
	if err != nil {
		return tokensData{}, err
	}
	now := s.Now()
	d := tokensData{Expiries: tokenExpiries, Scopes: tokenScopes, BaseURL: baseURL(r)}
	for _, t := range ts {
		row := tokenRow{APIToken: t, State: "Active"}
		switch {
		case t.RevokedAt != nil:
			row.State = "Revoked"
		case t.Expired(now):
			row.State = "Expired"
		}
		d.Tokens = append(d.Tokens, row)
	}
	return d, nil
}

// baseURL is this server's address as the browser sees it.
func baseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *server) tokensPage(w http.ResponseWriter, r *http.Request) {
	d, err := s.tokensData(r)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "settings_tokens",
		s.settingsView(r, "tokens", tokenDefaults(), nil, d))
}

func tokenDefaults() map[string]string {
	return map[string]string{"expires": tokenExpiries[0].Key, "scope": tokenScopes[0].Key}
}

func (s *server) tokenCreate(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	expires, scope := r.PostFormValue("expires"), r.PostFormValue("scope")
	if scope == "" {
		scope = store.ScopeRead
	}
	form := map[string]string{"name": name, "expires": expires, "scope": scope}
	errs := formErrors{}
	switch {
	case name == "":
		errs["name"] = "Give the token a name, such as the computer or script that will use it."
	case len([]rune(name)) > maxTokenName:
		errs["name"] = "Keep the name under 100 characters."
	}
	days, known := -1, false
	for _, e := range tokenExpiries {
		if e.Key == expires {
			days, known = e.Days, true
		}
	}
	if !known {
		errs["expires"] = "Choose when the token expires."
	}
	if scope != store.ScopeRead && scope != store.ScopeWrite {
		errs["scope"] = "Choose what the token may do."
	}
	if len(errs) > 0 {
		d, err := s.tokensData(r)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		s.render(w, r, http.StatusUnprocessableEntity, "settings_tokens", s.settingsView(r, "tokens", form, errs, d))
		return
	}

	token, prefix, hash, err := auth.NewAPIToken()
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	now := s.Now()
	var exp *time.Time
	if days > 0 {
		t := now.Add(time.Duration(days) * 24 * time.Hour)
		exp = &t
	}
	if _, err := s.Store.CreateAPIToken(r.Context(), name, scope, prefix, hash, exp, now); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.Logger.Info("API token created", "name", name, "prefix", prefix, "scope", scope)

	// Shown on this response only: it isn't stored, and the page isn't
	// cached (Cache-Control: no-store on every page).
	d, err := s.tokensData(r)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d.NewToken, d.NewName = token, name
	s.render(w, r, http.StatusOK, "settings_tokens",
		s.settingsView(r, "tokens", tokenDefaults(), nil, d))
}

func (s *server) tokenRevoke(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		s.notFound(w, r)
		return
	}
	err = s.Store.RevokeAPIToken(r.Context(), id, s.Now())
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.Logger.Info("API token revoked", "id", id)
	http.Redirect(w, r, "/settings/tokens?done=tokenrevoked", http.StatusSeeOther)
}
