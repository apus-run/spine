package http

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScopedActionTenantIsolation(t *testing.T) {
	for _, plainFirst := range []bool{false, true} {
		for _, alias := range []string{"p0", "id"} {
			s := NewServer(PathPrefix("/tenants/{id:[0-9]+}"))
			r := s.Route("/")
			plain := func() {
				r.POST("/books/{id}", func(c Context) error { return c.String(200, c.Request().PathValue("id")+"|"+c.Vars().Get("id")) })
			}
			if plainFirst {
				plain()
			}
			r.HandleBindings("POST", "/books/{"+alias+"}", RouteBinding{
				Template: "/books/{book}:publish", Action: "publish",
				Bindings: []PathBinding{{Field: "book", Segments: []string{"*"}, Wildcards: []string{alias}}},
				Handler:  func(c Context) error { return c.String(202, c.Request().PathValue("id")+"|"+c.Vars().Get("book")) },
			})
			if !plainFirst {
				plain()
			}
			for _, tc := range []struct {
				path string
				code int
				body string
			}{
				{"/tenants/12/books/78:publish", 202, "12|78"},
				{"/tenants/12/books/78", 200, "12|78"},
				{"/tenants/53/books/a%2Fb:publish", 202, "53|a/b"},
				{"/tenants/12/books/78:unknown", 404, ""},
			} {
				w := httptest.NewRecorder()
				s.ServeHTTP(w, httptest.NewRequest("POST", tc.path, nil))
				if w.Code != tc.code || tc.body != "" && w.Body.String() != tc.body {
					t.Errorf("plainFirst=%t alias=%s %s: %d %q", plainFirst, alias, tc.path, w.Code, w.Body.String())
				}
			}
		}
	}
}

// Values recorded with Gorilla v1.8.0 PathPrefix(...).Subrouter() and
// /files/{rest:.*}. The parent and the joined route capture independently.
func TestGorillaAmbiguousScope(t *testing.T) {
	for _, tc := range []struct{ expr, tenant, file string }{
		{"(?:acme|acme/files/b)", "acme", "b/files/c"},
		{"(?:acme/files/b|acme)", "acme/files/b", "c"},
		{".+?", "a", "b/files/c"},
		{".+", "acme/files/b/files/c", "c"},
		{"[a-z]+", "acme", "b/files/c"},
	} {
		for _, generated := range []bool{true, false} {
			s := NewServer(PathPrefix("/tenants/{t:" + tc.expr + "}"))
			r := s.Route("/")
			fn := func(c Context) error { return c.String(200, c.Request().PathValue("t")+"|"+c.Vars().Get("rest")) }
			if generated {
				r.HandleBindings("GET", "/files/{p0...}", RouteBinding{
					Template: "/files/{rest=**}", Bindings: []PathBinding{{Field: "rest", Segments: []string{"**"}, Wildcards: []string{"p0"}}}, Handler: fn,
				})
			} else {
				r.GET("/files/{rest...}", fn)
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest("GET", "/tenants/acme/files/b/files/c", nil))
			if w.Code != 200 || w.Body.String() != tc.tenant+"|"+tc.file {
				t.Errorf("%s generated=%t got %d %q", tc.expr, generated, w.Code, w.Body.String())
			}
		}
	}
}

func TestSharedNamespaceIsolation(t *testing.T) {
	for _, extra := range []string{"/api/{lang:en|zh}/assets", "/api/{name:[a-z]+}/images/{id:[0-9]+}", "/api/{x:.+}/images/{id:[0-9]+}"} {
		s := NewServer()
		r := s.Route("/")
		r.HandleBindings("POST", "/api/rpc/{id}", RouteBinding{
			Template: "/api/rpc/{id}", Bindings: []PathBinding{{Field: "id", Segments: []string{"*"}, Wildcards: []string{"id"}}},
			Handler: func(c Context) error { return c.String(200, c.Vars().Get("id")) },
		})
		r.GET(extra, func(Context) error { return nil })
		for path, want := range map[string]string{"/api/rpc/%2E%2E?q=1": "..", "/api/rpc/a%2F..%2Fb": "a/../b"} {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
			if w.Code != 200 || w.Body.String() != want {
				t.Errorf("%s %s: %d %q location=%q", extra, path, w.Code, w.Body.String(), w.Header().Get("Location"))
			}
		}
	}
}

func TestLongScopeCaptures(t *testing.T) {
	for _, tc := range []struct{ prefix, pattern, path, want string }{
		{"/tenants/{t:.+}", "/books/{id}", "/tenants/acme/books/" + strings.Repeat("p%2F", 1024) + "q", strings.Repeat("p/", 1024) + "q"},
		{"/tenants/{t:.+}/v1", "/files/{id...}", "/tenants/acme/v1" + strings.Repeat("/files", 1024) + "/q", strings.Repeat("files/", 1023) + "q"},
	} {
		s := NewServer(PathPrefix(tc.prefix))
		s.Route("/").GET(tc.pattern, func(c Context) error { return c.String(200, c.Vars().Get("id")) })
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != 200 || w.Body.String() != tc.want {
			t.Errorf("%s got %d length=%d", tc.pattern, w.Code, w.Body.Len())
		}
	}
}

func TestOverlappingStaticSuffix(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	for i := range 128 {
		pat := strings.TrimSuffix(overlapPattern(i, 7), "/item")
		r.GET(pat+"/books/item", func(c Context) error { return c.String(200, fmt.Sprint(i)) })
	}
	base := "/api" + strings.Repeat("/a", 7)
	r.POST(base+"/other/item", func(c Context) error { return c.String(201, "post") })
	r.PUT(base+"/{kind}/item", func(c Context) error { return c.String(202, c.Vars().Get("kind")) })
	for _, tc := range []struct {
		method, path string
		code         int
		allow        string
	}{
		{"GET", "/books/item", 200, ""},
		{"GET", "/%62ooks/item", 200, ""},
		{"GET", "/other/item", 405, "POST, PUT"},
		{"DELETE", "/books/item", 405, "GET, HEAD, PUT"},
		{"GET", "/books/other", 404, ""},
		{"PUT", "/other/item", 202, ""},
		{"GET", "/books/item/", 301, ""},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(tc.method, base+tc.path, nil))
		if w.Code != tc.code || w.Header().Get("Allow") != tc.allow || tc.code == 200 && w.Body.String() != "0" {
			t.Errorf("%s %s got %d %q", tc.method, tc.path, w.Code, w.Header())
		}
	}
}

func TestJoinedScopeActionAndMethod(t *testing.T) {
	s := NewServer(PathPrefix("/tenants/{id:(?:acme|acme/files/b)}"))
	r := s.Route("/")
	r.POST("/files/{id...}", func(c Context) error {
		return c.String(200, "plain "+c.Request().PathValue("id")+" "+c.Vars().Get("id"))
	})
	r.HandleBindings("POST", "/files/{p0...}", RouteBinding{
		Template: "/files/{path=**}:publish",
		Action:   "publish",
		Bindings: []PathBinding{{Field: "path", Segments: []string{"**"}, Wildcards: []string{"p0"}}},
		Handler: func(c Context) error {
			return c.String(202, "publish "+c.Request().PathValue("id")+" "+c.Vars().Get("path"))
		},
	})
	r.GET("/files/{id:[a-z]+}", func(c Context) error { return c.String(200, c.Request().PathValue("id")+" "+c.Vars().Get("id")) })
	for _, tc := range []struct {
		method, path string
		code         int
		body, allow  string
	}{
		{"POST", "/tenants/acme/files/b/files/c", 200, "plain acme b/files/c", ""},
		{"POST", "/tenants/acme/files/b/files/c:publish", 202, "publish acme b/files/c", ""},
		{"POST", "/tenants/acme/files/a%2Fb:publish", 202, "publish acme a/b", ""},
		{"POST", "/tenants/acme/files/b/files/c:unknown", 404, "", ""},
		{"PUT", "/tenants/acme/files/b/files/c:publish", 405, "", "POST"},
		{"GET", "/tenants/acme/files/b/files/c", 200, "acme c", ""},
		{"PUT", "/tenants/acme/files/b/files/c", 405, "", "GET, HEAD, POST"},
		{"POST", "/tenants/acme/files/", 200, "plain acme ", ""},
		{"POST", "/tenants/acme/files", 301, "", ""},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || tc.body != "" && w.Body.String() != tc.body || w.Header().Get("Allow") != tc.allow {
			t.Errorf("%s %s: %d %q allow=%q", tc.method, tc.path, w.Code, w.Body.String(), w.Header().Get("Allow"))
		}
	}
}
