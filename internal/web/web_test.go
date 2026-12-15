package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeDB struct{ err error }

func (f fakeDB) Ping(context.Context) error { return f.err }

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHealthzOK(t *testing.T) {
	rec := get(t, New(Deps{DB: fakeDB{}}), "/healthz")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "ok" {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}

func TestHealthzDatabaseDown(t *testing.T) {
	rec := get(t, New(Deps{DB: fakeDB{err: errors.New("disk on fire")}}), "/healthz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "disk on fire") {
		t.Error("internal error leaked into the response")
	}
}

func TestHomeShowsVersion(t *testing.T) {
	rec := get(t, New(Deps{DB: fakeDB{}, Version: "v0.1.0"}), "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "v0.1.0") {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}

func TestUnknownPath404(t *testing.T) {
	if rec := get(t, New(Deps{DB: fakeDB{}}), "/nope"); rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}
