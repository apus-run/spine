package legacymux_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	spinehttp "github.com/apus-run/spine/v3/transport/http"
	"github.com/apus-run/spine/v3/transport/http/legacymux"
)

func TestLegacyMuxCompat(t *testing.T) {
	srv := spinehttp.NewServer()
	r := srv.Route("/")

	legacymux.Handle(r, http.MethodGet, "/v1/items/{id:[0-9]+}", func(c spinehttp.Context) error {
		return c.String(200, "num:"+c.Request().PathValue("id"))
	})
	legacymux.Handle(r, http.MethodGet, "/v1/books/{book.name}", func(c spinehttp.Context) error {
		return c.String(200, "book:"+c.Request().PathValue("book.name"))
	})
	legacymux.Handle(r, http.MethodGet, "/v1/{name=projects/*/books/*}", func(c spinehttp.Context) error {
		return c.String(200, "res:"+c.Request().PathValue("name"))
	})
	legacymux.Handle(r, http.MethodGet, "/v1/regex/{name:messages/[^/]+}", func(c spinehttp.Context) error {
		return c.String(200, "re:"+c.Request().PathValue("name"))
	})
	legacymux.Handle(r, http.MethodGet, "/v1/star/{name:messages/.*}", func(c spinehttp.Context) error {
		return c.String(200, "star:"+c.Request().PathValue("name"))
	})
	legacymux.Handle(r, http.MethodPost, "/v1/{name=books/*}:publish", func(c spinehttp.Context) error {
		return c.String(200, "pub:"+c.Request().PathValue("name"))
	})
	legacymux.Handle(r, http.MethodGet, "/v1/digit/{0id}", func(c spinehttp.Context) error {
		return c.String(200, "dig:"+c.Request().PathValue("0id"))
	})

	for _, tc := range []struct {
		method, path, body string
		code               int
	}{
		{"GET", "/v1/items/42", "num:42", 200},
		{"GET", "/v1/items/abc", "", 404},
		{"GET", "/v1/books/hobbit", "book:hobbit", 200},
		{"GET", "/v1/projects/acme/books/7", "res:projects/acme/books/7", 200},
		{"GET", "/v1/regex/messages/a", "re:messages/a", 200},
		{"GET", "/v1/regex/messages/a/b", "", 404},
		{"GET", "/v1/star/messages/a/b", "star:messages/a/b", 200},
		{"POST", "/v1/books/42:publish", "pub:books/42", 200},
		{"POST", "/v1/books/42:unknown", "", 404},
		{"GET", "/v1/digit/99", "dig:99", 200},
	} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || (tc.code == 200 && w.Body.String() != tc.body) {
			t.Errorf("%s %s: got %d %q want %d %q", tc.method, tc.path, w.Code, w.Body.String(), tc.code, tc.body)
		}
	}
}

func TestLegacyMuxVarsAndNotFound(t *testing.T) {
	filterRan := false
	srv := spinehttp.NewServer(spinehttp.NotFoundHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("custom-404"))
	})))
	r := srv.Route("/")

	legacymux.Handle(r, http.MethodGet, "/v1/books/{book.name}", func(c spinehttp.Context) error {
		return c.String(200, c.Vars().Get("book.name"))
	})
	legacymux.Handle(r, http.MethodGet, "/v1/{name=projects/*/books/*}", func(c spinehttp.Context) error {
		vars := c.Vars()
		if len(vars) != 1 || vars.Get("name") != "projects/acme/books/7" {
			t.Errorf("unexpected vars: %v", vars)
		}
		return c.String(200, vars.Get("name"))
	})
	group := r.Group("/v1", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			filterRan = true
			next.ServeHTTP(w, req)
		})
	})

	legacymux.Handle(group, http.MethodGet, "/items/{id:[0-9]+}", func(c spinehttp.Context) error { return c.String(200, c.Vars().Get("id")) })

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest("GET", "/v1/books/hobbit", nil))
	if w.Code != 200 || w.Body.String() != "hobbit" {
		t.Fatalf("vars book.name: %d %q", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest("GET", "/v1/projects/acme/books/7", nil))
	if w.Code != 200 || w.Body.String() != "projects/acme/books/7" {
		t.Fatalf("vars composite: %d %q", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest("GET", "/v1/items/abc", nil))
	if w.Code != 404 || w.Body.String() != "custom-404" || filterRan {
		t.Fatalf("validator miss: code=%d body=%q filterRan=%v", w.Code, w.Body.String(), filterRan)
	}
}
