package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apus-run/spine/v3/transport"
)

// Specificity Precedence Matrix (Go 1.22+ contract):
// static literal > regex constraint > unconstrained wildcard, regardless of registration order.
func TestSpecificityPrecedenceMatrix(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "forward", true: "reverse"}[reverse], func(t *testing.T) {
			s := NewServer()
			r := s.Route("/")
			regStatic := func() { r.GET("/items/latest", func(c Context) error { return c.String(200, "static") }) }
			regRegexNum := func() {
				r.GET("/items/{id:[0-9]+}", func(c Context) error { return c.String(200, "num:"+c.Vars().Get("id")) })
			}
			regRegexAlpha := func() {
				r.GET("/items/{slug:[a-z]+}", func(c Context) error { return c.String(200, "alpha:"+c.Vars().Get("slug")) })
			}
			regWildcard := func() {
				r.GET("/items/{any}", func(c Context) error { return c.String(200, "wild:"+c.Request().PathValue("any")) })
			}
			if reverse {
				regWildcard()
				regRegexNum()
				regRegexAlpha()
				regStatic()
			} else {
				regStatic()
				regRegexNum()
				regRegexAlpha()
				regWildcard()
			}

			for _, tc := range []struct {
				path string
				want string
			}{
				{"/items/latest", "static"},
				{"/items/42", "num:42"},
				{"/items/hello", "alpha:hello"},
				{"/items/foo-42", "wild:foo-42"},
			} {
				w := httptest.NewRecorder()
				s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
				if w.Code != 200 || w.Body.String() != tc.want {
					t.Errorf("reverse=%t %s: got %d %q, want 200 %q", reverse, tc.path, w.Code, w.Body.String(), tc.want)
				}
			}
		})
	}
}

// F1: Conflicting ambiguous native patterns fail fast with readable diagnostics
// containing the template, pattern, and caller file:line.
func TestF1_ConflictDiagnostics(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	r.GET("/posts/{id}/edit", func(Context) error { return nil })

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		r.GET("/posts/latest/{action}", func(Context) error { return nil })
	}()
	if recovered == nil {
		t.Fatal("expected conflict panic for ambiguous ServeMux patterns")
	}
	msg, ok := recovered.(string)
	if !ok {
		t.Fatalf("expected formatted diagnostic string, got %T: %v", recovered, recovered)
	}
	for _, substr := range []string{"route conflict", "/posts/latest/{action}", "specificity_routes_test.go:"} {
		if !strings.Contains(msg, substr) {
			t.Errorf("diagnostic %q missing %q", msg, substr)
		}
	}
}

// F9: Unconstrained regex fallback followed by a same-shape route fails fast
// with an "unreachable" diagnostic.
func TestF9_UnreachableSameShapeRegex(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	r.GET("/files/{id:[^/]+}", func(Context) error { return nil })

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		r.GET("/files/{id:[0-9]+}", func(Context) error { return nil })
	}()
	if recovered == nil {
		t.Fatal("expected unreachable panic when registering after unconstrained regex")
	}
	msg := recovered.(string)
	if !strings.Contains(msg, "unreachable") || !strings.Contains(msg, "specificity_routes_test.go:") {
		t.Fatalf("unexpected diagnostic: %q", msg)
	}
}

// F3 + F4: Invalid :action and rejected regex return 404 (never bogus 405),
// do not invoke route filters, clear r.Pattern, and pin Operation to http.unmatched.
func TestF3F4_ActionAndRegexMissIsolation(t *testing.T) {
	var notFoundPattern, notFoundOp string
	filterCalls := 0
	s := NewServer(NotFoundHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notFoundPattern = r.Pattern
		if tr, ok := transport.FromServerContext(r.Context()); ok {
			notFoundOp = tr.Operation()
		}
		_, _ = w.Write([]byte("custom-404"))
	})))
	r := s.Route("/", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			filterCalls++
			next.ServeHTTP(w, req)
		})
	})
	r.HandleAction("GET", "/orders/{id}", "cancel", "/orders/{id}:cancel", func(c Context) error {
		return c.String(200, c.Request().PathValue("id"))
	})
	r.GET("/items/{id:[0-9]+}", func(c Context) error {
		return c.String(200, c.Vars().Get("id"))
	})

	for _, tc := range []struct {
		method, path string
		code         int
		allow        string
	}{
		{"GET", "/orders/:cancel", 404, ""},
		{"GET", "/orders/%3Acancel", 404, ""},
		{"POST", "/orders/42:other", 404, ""},
		{"POST", "/orders/42", 404, ""},
		{"POST", "/orders/42:cancel", 405, "GET, HEAD"},
		{"GET", "/orders/42:cancel", 200, ""},
		{"GET", "/items/abc", 404, ""},
		{"POST", "/items/abc", 404, ""},
		{"POST", "/items/42", 405, "GET, HEAD"},
	} {
		filterCalls = 0
		notFoundPattern, notFoundOp = "dirty", "dirty"
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || w.Header().Get("Allow") != tc.allow {
			t.Errorf("%s %s: got %d Allow=%q, want %d Allow=%q", tc.method, tc.path, w.Code, w.Header().Get("Allow"), tc.code, tc.allow)
		}
		if tc.code != 200 && filterCalls != 0 {
			t.Errorf("%s %s: route filter invoked %d times on miss", tc.method, tc.path, filterCalls)
		}
		if tc.code == 404 && (notFoundPattern != "" || notFoundOp != unmatchedOperation) {
			t.Errorf("%s %s: leaked metadata pattern=%q op=%q", tc.method, tc.path, notFoundPattern, notFoundOp)
		}
	}
}

// F8: Native single-segment and multi-segment wildcards must always populate
// r.PathValue via mux.ServeHTTP.
func TestF8_NativePathValuePopulated(t *testing.T) {
	s := NewServer()
	r := s.Route("/api")
	r.GET("/users/{uid}/posts/{pid}", func(c Context) error {
		return c.String(200, c.Request().PathValue("uid")+"|"+c.Request().PathValue("pid"))
	})
	r.GET("/files/{rest...}", func(c Context) error {
		return c.String(200, c.Request().PathValue("rest"))
	})
	for _, tc := range []struct {
		path, want string
	}{
		{"/api/users/u1/posts/p2", "u1|p2"},
		{"/api/users/a%2Fb/posts/c%2Fd", "a/b|c/d"},
		{"/api/files/dir/sub/doc.txt", "dir/sub/doc.txt"},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != 200 || w.Body.String() != tc.want {
			t.Errorf("%s: got %d %q, want 200 %q", tc.path, w.Code, w.Body.String(), tc.want)
		}
	}
}

func TestInvalidRegexRejectedAtRegistration(t *testing.T) {
	for _, pattern := range []string{"/{id:}", "/{id:[}", "/{id:(a|b)}", "/{id:a)}/{name:(b}"} {
		t.Run(pattern, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected registration to reject invalid constraint")
				}
			}()
			NewServer().Route("/").GET(pattern, func(Context) error { return nil })
		})
	}
}

func TestScopedRegexPrefixAndBindings(t *testing.T) {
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
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, tc.path, nil))
		if w.Code != tc.code || (tc.code == 200 && w.Body.String() != tc.body) {
			t.Errorf("%s: status=%d body=%q location=%q", tc.path, w.Code, w.Body.String(), w.Header().Get("Location"))
		}
	}
}
