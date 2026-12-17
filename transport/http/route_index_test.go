package http

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// The numeric tenant and non-numeric miss agree with Gorilla v1.8.0
// PathPrefix(...).Subrouter() and PathPrefix(...).Handler(). D3 also
// requires a segment boundary, even when a constraint matches a prefix.
func TestRegexPrefix(t *testing.T) {
	const prefix = "/tenants/{id:[0-9]{2}}"
	for _, kind := range []string{"scope", "mount"} {
		t.Run(kind, func(t *testing.T) {
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Tenant", r.PathValue("id"))
				w.WriteHeader(204)
			})
			var s *Server
			if kind == "scope" {
				s = NewServer(PathPrefix(prefix))
				s.HandleHeader("X-Test", "true", h)
				s.Handle("/health", h)
			} else {
				s = NewServer()
				s.HandlePrefix(prefix, h)
				s.Route("/").GET("/tenants/42/health", func(c Context) error { return c.String(200, "late") })
			}
			for _, tc := range []struct {
				path   string
				header bool
				code   int
				tenant string
			}{
				{"/tenants/42/health", false, 204, "42"},
				{"/tenants/ab/health", false, 404, ""},
				{"/tenants/42xyz/health", false, 404, ""},
				{"/tenants/123/health", false, 404, ""},
				{"/tenants/42", true, 204, "42"},
				{"/tenants/42/nested/resource", true, 204, "42"},
				{"/tenants/xx/health", true, 404, ""},
			} {
				req := httptest.NewRequest("GET", tc.path, nil)
				if tc.header {
					req.Header.Set("X-Test", "true")
				}
				w := httptest.NewRecorder()
				s.ServeHTTP(w, req)
				if w.Code != tc.code || w.Header().Get("Tenant") != tc.tenant {
					t.Errorf("%s: status=%d tenant=%q", tc.path, w.Code, w.Header().Get("Tenant"))
				}
			}
		})
	}
}

func TestRegexPrefixWithBindings(t *testing.T) {
	s := NewServer(PathPrefix("/tenants/{id:[0-9]{2}}"))
	r := s.Route("/v1")
	r.HandleBindings("POST", "/books/{id}", RouteBinding{
		Template: "/books/{book}:publish", Action: "publish",
		Bindings: []PathBinding{{Field: "book", Segments: []string{"*"}, Wildcards: []string{"id"}}},
		Handler: func(c Context) error {
			return c.String(200, c.Request().PathValue("id")+" "+c.Vars().Get("book")+" "+c.Request().URL.EscapedPath())
		},
	})
	for _, tc := range []struct {
		path string
		code int
		body string
	}{
		{"/tenants/42/v1/books/a%2Fb:publish", 200, "42 a/b /tenants/42/v1/books/a%2Fb:publish"},
		{"/tenants/%34%32/v1/books/1:publish", 200, "42 1 /tenants/%34%32/v1/books/1:publish"},
		{"/tenants/aa/v1/books/a:publish", 404, ""},
		{"/tenants/42/v1/books/a:unknown", 404, ""},
		{"/tenants/42/v1/books/a:publish/", 301, ""},
		{"/tenants/42/v1/books/a%2Fb:publish/", 301, ""},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("POST", tc.path, nil))
		if w.Code != tc.code || tc.code == 200 && w.Body.String() != tc.body || tc.code == 301 && w.Header().Get("Location") != strings.TrimSuffix(tc.path, "/") {
			t.Errorf("%s: status=%d body=%q location=%q", tc.path, w.Code, w.Body.String(), w.Header().Get("Location"))
		}
	}
}

func TestNativeMissPruning(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	h := func(c Context) error { return c.String(200, "ok") }
	for i := range 128 {
		r.GET(overlapPattern(i, 7), h)
	}
	base := "/api" + strings.Repeat("/a", 7)
	s.HandlePrefix("/assets/", http.NotFoundHandler())
	r.GET("/unrelated"+strings.Repeat("/b", 7)+"/other", h)
	r.HEAD(base+"/item", func(c Context) error { return c.String(202, "head") })
	r.Handle("REPORT", base+"/{what}", h)
	r.POST("/api/{rest:.+}/item", h)
	r.DELETE("/api/{rest:.+}/items", h)
	r.PUT("/api/{rest...}", h)
	for _, tc := range []struct {
		method, path string
		code         int
		allow        string
	}{
		{"HEAD", base + "/item", 202, ""},
		{"PUT", base + "/other", 200, ""},
		{"POST", base + "/item", 200, ""},
		{"GET", base + "/%69tem", 200, ""},
		{"PATCH", base + "/item", 405, "GET, HEAD, POST, PUT, REPORT"},
		{"PATCH", base + "/other", 405, "PUT, REPORT"},
		{"DELETE", base + "/other", 405, "PUT, REPORT"},
		{"REPORT", base + "/item", 200, ""},
		{"PATCH", "/unrelated", 404, ""},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || w.Header().Get("Allow") != tc.allow {
			t.Errorf("%s %s: status=%d Allow=%q", tc.method, tc.path, w.Code, w.Header().Get("Allow"))
		}
	}
}

func TestMethodMaskOverflow(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	const count = 70
	want := make([]string, 0, count)
	for i := range count {
		method := fmt.Sprintf("CUSTOM%d", i)
		want = append(want, method)
		r.Handle(method, "/{id}/item", func(c Context) error { return c.String(200, method) })
		r.Handle(method, "/a/{name}", func(c Context) error { return c.String(201, "late") })
	}
	slices.Sort(want)
	for _, method := range []string{"GET", "CUSTOM69"} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(method, "/a/item", nil))
		if method == "GET" {
			if w.Code != 405 || w.Header().Get("Allow") != strings.Join(want, ", ") {
				t.Fatalf("status=%d allow=%q", w.Code, w.Header().Get("Allow"))
			}
		} else if w.Code != 200 || w.Body.String() != method {
			t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
		}
	}
}

func TestUnrelatedRegexKeepsNativeEscapes(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	r.GET("/rpc/{id}", func(c Context) error { return c.String(200, c.Vars().Get("id")) })
	r.GET("/other/{id:[0-9]+}", func(Context) error { return nil })
	for target, want := range map[string]string{"/rpc/a%2Fb": "a/b", "/rpc/%2E%2E": "..", "/rpc/a%252Fb": "a%2Fb"} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
		if w.Code != 200 || w.Body.String() != want {
			t.Errorf("%s: status=%d body=%q", target, w.Code, w.Body.String())
		}
	}
}

// Recorded independently with Gorilla Mux v1.8.0, StrictSlash(true),
// PathPrefix(prefix).Subrouter().HandleFunc("/v1/books/{id}", ...).
// The parent prefix publishes its own capture even when the child needs
// a different split of the same path to match.
func TestGorillaScopedBindings(t *testing.T) {
	for _, tc := range []struct{ prefix, path, tenant string }{
		{"/tenants/{t:.+}", "/tenants/acme/v1/books/42", "acme/v1/books/42"},
		{"/tenants/{t:.+}", "/tenants/eu/acme/v1/books/42", "eu/acme/v1/books/42"},
		{"/tenants/{t:(?:acme|acme/v1)}", "/tenants/acme/v1/v1/books/42", "acme"},
		{"/tenants/{t:[a-z]+}", "/tenants/acme%2Fv1/books/42", "acme"},
	} {
		for _, generated := range []bool{true, false} {
			s := NewServer(PathPrefix(tc.prefix))
			r := s.Route("/v1")
			calls := 0
			fn := func(c Context) error {
				calls++
				if !generated && c.Vars().Get("t") != tc.tenant {
					t.Errorf("manual Vars=%v", c.Vars())
				}
				return c.String(200, c.Request().PathValue("t")+"|"+c.Vars().Get("id")+"|"+c.Request().URL.EscapedPath())
			}
			if generated {
				r.HandleBindings("GET", "/books/{p0}", RouteBinding{
					Template: "/books/{id}",
					Bindings: []PathBinding{{Field: "id", Segments: []string{"*"}, Wildcards: []string{"p0"}}},
					Handler:  fn,
				})
			} else {
				r.GET("/books/{id}", fn)
			}
			for _, req := range []struct {
				method, path string
				code         int
				want         string
			}{
				{"POST", tc.path, 405, "GET, HEAD"},
				{"GET", tc.path + "/?x=1", 301, strings.ReplaceAll(tc.path, "%2F", "/") + "?x=1"},
				{"GET", tc.path, 200, tc.tenant + "|42|" + tc.path},
			} {
				w := httptest.NewRecorder()
				s.ServeHTTP(w, httptest.NewRequest(req.method, req.path, nil))
				got := w.Body.String()
				switch req.code {
				case 301:
					got = w.Header().Get("Location")
				case 405:
					got = w.Header().Get("Allow")
				}
				if w.Code != req.code || got != req.want {
					t.Errorf("%s generated=%v %s %s got %d %q want %d %q", tc.prefix, generated, req.method, req.path, w.Code, got, req.code, req.want)
				}
			}
			if calls != 1 {
				t.Errorf("calls=%d, want 1", calls)
			}
		}
	}
}

func TestScopedPlainAndAction(t *testing.T) {
	for _, scope := range []string{"/tenants/{tenant:[a-z]+}", "/tenants/{tenant:.+}"} {
		for _, plainFirst := range []bool{true, false} {
			s := NewServer(PathPrefix(scope))
			r := s.Route("/")
			calls := 0
			plain := func() {
				r.POST("/books/{id}", func(c Context) error { calls++; return c.String(201, "plain "+c.Vars().Get("id")) })
			}
			action := func() {
				r.HandleBindings("POST", "/books/{p0}", RouteBinding{
					Template: "/books/{book}:publish",
					Action:   "publish",
					Bindings: []PathBinding{{Field: "book", Segments: []string{"*"}, Wildcards: []string{"p0"}}},
					Handler: func(c Context) error {
						calls++
						return c.String(202, "publish "+c.Vars().Get("book"))
					},
				})
			}
			if plainFirst {
				plain()
				action()
			} else {
				action()
				plain()
			}
			for _, tc := range []struct {
				suffix string
				code   int
				body   string
			}{
				{"42", 201, "plain 42"},
				{"42:publish", 202, "publish 42"},
				{"a%2Fb%3Apublish", 202, "publish a/b"},
				{"42:unknown", 404, ""},
				{":publish", 404, ""},
				{"42:publish/", 301, ""},
			} {
				calls = 0
				w := httptest.NewRecorder()
				s.ServeHTTP(w, httptest.NewRequest("POST", "/tenants/acme/books/"+tc.suffix, nil))
				if w.Code != tc.code || tc.body != "" && (calls != 1 || w.Body.String() != tc.body) || tc.body == "" && calls != 0 {
					t.Errorf("%s plainFirst=%v %s: status=%d body=%q calls=%d", scope, plainFirst, tc.suffix, w.Code, w.Body.String(), calls)
				}
			}
		}
	}
}

func TestRegexNamespaceIsolation(t *testing.T) {
	for _, extra := range []string{"/img-{n:[0-9]+}", "/{lang:en|zh}/assets", "/rpc/img-{n:[0-9]+}", "/other/{id:[0-9]+}"} {
		s := NewServer()
		r := s.Route("/")
		r.HandleBindings("POST", "/rpc/{id}", RouteBinding{
			Template: "/rpc/{id}",
			Bindings: []PathBinding{{Field: "id", Segments: []string{"*"}, Wildcards: []string{"id"}}},
			Handler:  func(c Context) error { return c.String(200, c.Vars().Get("id")) },
		})
		r.GET(extra, func(Context) error { return nil })
		for target, want := range map[string]string{"/rpc/%2E%2E?q=1": "..", "/rpc/a%2F..%2Fb": "a/../b", "/rpc/a%252Fb": "a%2Fb"} {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest("POST", target, nil))
			if w.Code != 200 || w.Body.String() != want {
				t.Errorf("%s %s: status=%d body=%q", extra, target, w.Code, w.Body.String())
			}
		}
	}
}

// More than one suffix may be a native route. Only a valid prefix can
// contribute a handler or a method to Allow. Later explicit HEAD still wins.
func TestScopeBoundaryEligibility(t *testing.T) {
	s := NewServer(PathPrefix("/tenants/{t:(?:acme|eu/acme|eu/acme/v1)}"))
	r := s.Route("/")
	h := func(code int) HandlerFunc {
		return func(c Context) error { return c.String(code, c.Request().PathValue("t")+" "+c.Vars().Get("id")) }
	}
	r.PUT("/{id}", h(201))
	r.GET("/v1/books/{id}", h(202))
	r.GET("/books/{id}", h(203))
	r.HEAD("/books/{id}", h(204))
	r.POST("/books/{id}", h(205))
	r.DELETE("/v1/books/{id:[0-9]+}", h(206))
	r.GET("/widgets/{id:[0-9]+}", h(207))
	for _, tc := range []struct {
		method, path string
		code         int
		body, allow  string
	}{
		{"GET", "/tenants/eu/acme/v1/books/42", 202, "eu/acme 42", ""},
		{"DELETE", "/tenants/eu/acme/v1/books/42", 206, "eu/acme 42", ""},
		{"HEAD", "/tenants/eu/acme/v1/books/42", 204, "", ""},
		{"GET", "/tenants/eu/acme/v1/widgets/42", 207, "eu/acme 42", ""},
		{"PATCH", "/tenants/eu/acme/v1/books/42", 405, "", "DELETE, GET, HEAD, POST"},
		{"PATCH", "/tenants/acme/v1/books/42", 405, "", "DELETE, GET, HEAD"},
		{"PATCH", "/tenants/acme/invalid/books/42", 404, "", ""},
		{"PATCH", "/tenants/eu/acme/v1/books/name", 405, "", "GET, HEAD, POST"},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || tc.body != "" && w.Body.String() != tc.body || w.Header().Get("Allow") != tc.allow {
			t.Errorf("%s %s: status=%d body=%q allow=%q", tc.method, tc.path, w.Code, w.Body.String(), w.Header().Get("Allow"))
		}
	}
}

func TestRepeatedAnchorsPreserveOrderAndAllow(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	// More distinct buckets than the inline set. The earliest registration
	// occurs last in the path, and the last bucket is repeated.
	for i := range 8 {
		pattern := fmt.Sprintf("/api/{before:.+}/r%d/{after:.+}", i)
		r.GET(pattern, func(c Context) error { return c.String(200, fmt.Sprintf("%d/%s", i, c.Vars().Get("after"))) })
	}
	r.HEAD("/api/{x:.+}/r4/{y:.+}", func(c Context) error { return c.String(202, "head") })
	r.POST("/api/{x:.+}/r2/{y:.+}", func(c Context) error { return c.String(201, "post") })
	const path = "/api/x/r7/r6/r5/r4/r3/r2/r1/r0/r0/end"
	for _, tc := range []struct {
		method      string
		code        int
		body, allow string
	}{
		{"GET", 200, "0/end", ""},
		{"HEAD", 202, "head", ""},
		{"POST", 201, "post", ""},
		{"PATCH", 405, "", "GET, HEAD, POST"},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(tc.method, path, nil))
		if w.Code != tc.code || tc.body != "" && w.Body.String() != tc.body || w.Header().Get("Allow") != tc.allow {
			t.Errorf("%s: status=%d body=%q allow=%q", tc.method, w.Code, w.Body.String(), w.Header().Get("Allow"))
		}
	}
}
