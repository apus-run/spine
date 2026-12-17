package http

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/apus-run/spine/v3/transport"
)

// The snapshot was captured outside this module with Gorilla Mux v1.8.0:
// NewRouter().StrictSlash(true), HandleFunc(...).Methods(method) in list
// order, httptest.NewRequest and Recorder (no redirect following). Handler
// numbers are one-based, zero means no business handler. Keep the oracle
// independent of Spine and its dependency graph.
func TestGorillaRouteParity(t *testing.T) {
	data, err := os.ReadFile("testdata/gorilla-v1.8.0.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string
		Routes   []string
		Requests []struct {
			Method, Path, Location string
			Status, Handler        int
			Vars                   map[string]string
		}
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			s := NewServer()
			var selected, calls, filters int
			var vars map[string]string
			r := s.Route("/", func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					filters++
					next.ServeHTTP(w, req)
				})
			})
			for i, registration := range tc.Routes {
				method, pattern, _ := strings.Cut(registration, " ")
				r.Handle(method, pattern, func(c Context) error {
					selected = i + 1
					calls++
					tr, _ := transport.FromServerContext(c)
					if tr.Operation() != pattern || tr.(Transporter).PathTemplate() != pattern {
						t.Errorf("wrong template for %s", registration)
					}
					vars = make(map[string]string)
					for key, values := range c.Vars() {
						vars[key] = values[0]
						if got := c.Request().PathValue(key); got != values[0] {
							t.Errorf("PathValue(%q)=%q, want %q", key, got, values[0])
						}
					}
					return nil
				})
			}
			for _, req := range tc.Requests {
				selected, calls, filters, vars = 0, 0, 0, nil
				w := httptest.NewRecorder()
				s.ServeHTTP(w, httptest.NewRequest(req.Method, req.Path, nil))
				if w.Code != req.Status || w.Header().Get("Location") != req.Location || selected != req.Handler || !maps.Equal(vars, req.Vars) {
					t.Errorf("%s %s: got %d location=%q handler=%d vars=%v; want %+v", req.Method, req.Path, w.Code, w.Header().Get("Location"), selected, vars, req)
				}
				if calls > 1 || filters != calls {
					t.Errorf("%s: handlers=%d filters=%d", req.Path, calls, filters)
				}
			}
		})
	}
}

func TestConstrainedMethodsAndAllow(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	h := func(Context) error { return nil }
	r.GET("/items/{id:[0-9]+}", h)
	r.POST("/items/{slug:[a-z]+}", h)
	r.DELETE("/items/{id}", h)
	for path, want := range map[string]string{"/items/12": "DELETE, GET, HEAD", "/items/foo": "DELETE, POST", "/items/foo-1": "DELETE"} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("PUT", path, nil))
		if w.Code != 405 || w.Header().Get("Allow") != want {
			t.Errorf("%s: status=%d Allow=%q, want %q", path, w.Code, w.Header().Get("Allow"), want)
		}
	}
}

func TestOrderedMatchingAcrossPrefixes(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	r.GET("/api/books/{id:[0-9]+}", func(c Context) error { return c.String(200, "number") })
	r.GET("/api/{rest:.+}", func(c Context) error { return c.String(200, "fallback") })
	r.GET("/api/books/latest", func(c Context) error { return c.String(200, "static") })
	r.HEAD("/api/books/{name}", func(c Context) error { return c.String(200, "explicit HEAD") })
	for _, tc := range []struct{ method, path, want string }{
		{"GET", "/api/books/42", "number"},
		{"GET", "/api/books/latest", "fallback"},
		{"HEAD", "/api/books/42", "explicit HEAD"},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != 200 || w.Body.String() != tc.want {
			t.Errorf("%s %s: %d %q", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func TestRegexRouteBindingAndCustomMiss(t *testing.T) {
	s := NewServer(PathPrefix("/api"), NotFoundHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tr, _ := transport.FromServerContext(r.Context())
		if r.Pattern != "" || tr.Operation() != unmatchedOperation {
			t.Errorf("metadata on miss: %q %q", r.Pattern, tr.Operation())
		}
		_, _ = w.Write([]byte("custom"))
	})))
	r := s.Route("/projects/{project}")
	r.GET("/files/{file:[a-z]+}.{ext:jpg|png}", func(c Context) error {
		var in struct {
			Project string `json:"project"`
			File    string `json:"file"`
			Ext     string `json:"ext"`
		}
		if err := c.BindVars(&in); err != nil {
			return err
		}
		return c.String(200, in.Project+"/"+in.File+"."+in.Ext)
	})
	for _, tc := range []struct {
		path string
		code int
		body string
	}{
		{"/api/projects/acme/files/logo.png", 200, "acme/logo.png"},
		{"/api/projects/acme/files/logo.gif", 404, "custom"},
		{"/api/projects/acme/files/logo.gif/", 404, "custom"},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.code || w.Body.String() != tc.body {
			t.Errorf("%s: %d %q", tc.path, w.Code, w.Body.String())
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

func TestCompiledActionEligibility(t *testing.T) {
	for _, extra := range []bool{false, true} {
		s := NewServer()
		calls := 0
		r := s.Route("/", func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				next.ServeHTTP(w, r)
			})
		})
		r.HandleAction("GET", "/orders/{id}", "cancel", "/orders/{id}:cancel", func(c Context) error { return c.String(200, c.Request().PathValue("id")) })
		if extra {
			r.GET("/unrelated", func(Context) error { return nil })
		}
		for _, tc := range []struct {
			method, path string
			code         int
			allow        string
		}{
			{"GET", "/orders/:cancel", 404, ""},
			{"GET", "/orders/%3Acancel", 404, ""},
			{"GET", "/orders/:cancel/", 404, ""},
			{"GET", "/orders/42:cancel/", 301, ""},
			{"POST", "/orders/42:other", 404, ""},
			{"POST", "/orders/42", 404, ""},
			{"POST", "/orders/:cancel", 404, ""},
			{"POST", "/orders/42:cancel", 405, "GET, HEAD"},
			{"GET", "/orders/42:cancel", 200, ""},
		} {
			calls = 0
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.code || w.Header().Get("Allow") != tc.allow || (tc.code != 200 && calls != 0) {
				t.Errorf("extra=%t %s %s: %d Allow=%q calls=%d", extra, tc.method, tc.path, w.Code, w.Header().Get("Allow"), calls)
			}
		}
	}
}

func TestEquivalentCompiledRegistrations(t *testing.T) {
	for _, first := range []string{"/posts/list", "/posts/%6cist"} {
		s := NewServer()
		r := s.Route("/")
		for _, p := range []string{first, "/posts/list", "/posts/%6cist"} {
			r.HandleBindings("GET", p, RouteBinding{
				Template: p,
				Handler:  func(c Context) error { return c.String(200, p) },
			})
		}
		for _, path := range []string{"/posts/list", "/posts/%6Cist"} {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			if w.Code != 200 || w.Body.String() != first {
				t.Errorf("%s: %d %q, want %q", path, w.Code, w.Body.String(), first)
			}
		}
	}
}

func TestRegexExplicitSlashTwins(t *testing.T) {
	for _, strict := range []bool{true, false} {
		srv := NewServer(StrictSlash(strict))
		for _, suffix := range []string{"", "/"} {
			srv.Route("/").GET("/users/{id:[0-9]+}"+suffix, func(c Context) error {
				return c.String(200, c.Vars().Get("id")+suffix)
			})
		}
		for _, id := range []string{"42", "42/"} {
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, httptest.NewRequest("GET", "/users/"+id, nil))
			if w.Code != 200 || w.Body.String() != id {
				t.Errorf("strict=%t path=%s: %d %q", strict, id, w.Code, w.Body.String())
			}
		}
	}
}

func TestLiteralPercentMounts(t *testing.T) {
	srv := NewServer(PathPrefix("/%61"))
	srv.HandlePrefix("/%62", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	r := srv.Route("/%63")
	h := func(c Context) error { return c.String(200, "ok") }
	r.GET("/manual", h)
	r.HandleBindings("GET", "/compiled", RouteBinding{Template: "/compiled", Handler: h})
	for target, want := range map[string]int{
		"/%2561/%2562/child": 204, "/%2561/%2563/manual": 200, "/%2561/%2563/compiled": 200,
		"/a/b/child": 404, "/%2561/c/compiled": 404,
	} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
		if w.Code != want {
			t.Errorf("%s: got %d, want %d", target, w.Code, want)
		}
	}
}

func TestRegexEncodedTailStrictSlashOff(t *testing.T) {
	s := NewServer(StrictSlash(false))
	s.Route("/").POST("/orders/{id:[0-9]+}", func(c Context) error { return c.String(200, "called") })
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", "/orders/42%2F", nil))
	if w.Code != 404 || w.Header().Get("Location") != "" {
		t.Fatalf("status=%d location=%q", w.Code, w.Header().Get("Location"))
	}
}

func TestPruningPreservesExplicitHeadAndMethodMiss(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	r.GET("/{tenant}/items/{id}", func(c Context) error { return c.String(200, "get") })
	r.HEAD("/acme/items/{id:[0-9]+}", func(c Context) error { return c.String(202, "head") })
	r.POST("/acme/items/{id}", func(c Context) error { return c.String(201, "post") })
	for _, tc := range []struct {
		method, id string
		status     int
		allow      string
	}{
		{"HEAD", "42", 202, ""}, {"HEAD", "other", 200, ""}, {"POST", "42", 201, ""}, {"DELETE", "42", 405, "GET, HEAD, POST"},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(tc.method, "/acme/items/"+tc.id, nil))
		if w.Code != tc.status || w.Header().Get("Allow") != tc.allow {
			t.Errorf("%s/%s: status=%d allow=%q", tc.method, tc.id, w.Code, w.Header().Get("Allow"))
		}
	}
}
