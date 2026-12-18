package http

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

type benchmarkWriter struct {
	header http.Header
	status int
}

func (w *benchmarkWriter) Header() http.Header         { return w.header }
func (w *benchmarkWriter) WriteHeader(code int)        { w.status = code }
func (w *benchmarkWriter) Write(p []byte) (int, error) { return len(p), nil }

// Step 0: Identical empty handler across all scenarios to avoid handler allocation noise.
func benchmarkEmptyHandler(c Context) error {
	c.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func benchmarkRawEmptyHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func runBench(b *testing.B, h http.Handler, method, path string, want int) {
	req := httptest.NewRequest(method, path, nil)
	w := &benchmarkWriter{header: make(http.Header)}
	b.ReportAllocs()
	for b.Loop() {
		w.status = 200
		h.ServeHTTP(w, req)
		if w.status != want {
			b.Fatalf("%s %s: status %d, want %d", method, path, w.status, want)
		}
	}
}

// Big-table direct comparison (200 routes) against native net/http.ServeMux.
func BenchmarkBigTable200_VsNativeServeMux(b *testing.B) {
	const routeCount = 200
	native := http.NewServeMux()
	srv := NewServer(StrictSlash(false))
	r := srv.Route("/")

	for i := range routeCount {
		p := fmt.Sprintf("/api/v1/orgs/{org}/repos/r%d/issues/{id}", i)
		native.HandleFunc("GET "+p, benchmarkRawEmptyHandler)
		r.GET(p, benchmarkEmptyHandler)
	}

	target := fmt.Sprintf("/api/v1/orgs/acme/repos/r%d/issues/42", routeCount-1)
	b.Run("native-ServeMux/hit", func(b *testing.B) { runBench(b, native, http.MethodGet, target, 204) })
	b.Run("spine-Server/hit", func(b *testing.B) { runBench(b, srv, http.MethodGet, target, 204) })
	b.Run("native-ServeMux/404", func(b *testing.B) { runBench(b, native, http.MethodGet, "/api/v1/missing/path", 404) })
	b.Run("spine-Server/404", func(b *testing.B) { runBench(b, srv, http.MethodGet, "/api/v1/missing/path", 404) })
}

// Compare fast path, StrictSlash, :action, regex first-hit, regex fallback, and swapped-param remap
// using the exact same empty handler.
func BenchmarkDispatchScenarios(b *testing.B) {
	b.Run("native-fast-path", func(b *testing.B) {
		s := NewServer(StrictSlash(false))
		s.Route("/").GET("/users/{id}", benchmarkEmptyHandler)
		runBench(b, s, http.MethodGet, "/users/42", 204)
	})
	b.Run("strict-slash-enabled", func(b *testing.B) {
		s := NewServer(StrictSlash(true))
		s.Route("/").GET("/users/{id}", benchmarkEmptyHandler)
		runBench(b, s, http.MethodGet, "/users/42", 204)
	})
	b.Run("action-hit", func(b *testing.B) {
		s := NewServer()
		s.Route("/").HandleAction("POST", "/books/{id}", "publish", "/books/{id}:publish", benchmarkEmptyHandler)
		runBench(b, s, http.MethodPost, "/books/42:publish", 204)
	})
	b.Run("action-miss-404", func(b *testing.B) {
		s := NewServer()
		s.Route("/").HandleAction("POST", "/books/{id}", "publish", "/books/{id}:publish", benchmarkEmptyHandler)
		runBench(b, s, http.MethodPost, "/books/42:unknown", 404)
	})
	b.Run("swapped-wildcard-remap", func(b *testing.B) {
		s := NewServer()
		r := s.Route("/")
		r.POST("/v1/{a}/{b}", benchmarkEmptyHandler)
		r.HandleAction("POST", "/v1/{b}/{a}", "swap", "/v1/{b}/{a}:swap", benchmarkEmptyHandler)
		runBench(b, s, http.MethodPost, "/v1/first/second:swap", 204)
	})
	b.Run("regex-first-hit", func(b *testing.B) {
		s := NewServer()
		r := s.Route("/")
		r.GET("/items/{id:[0-9]+}", benchmarkEmptyHandler)
		r.GET("/items/{slug:[a-z]+}", benchmarkEmptyHandler)
		runBench(b, s, http.MethodGet, "/items/42", 204)
	})
	b.Run("regex-fallback-second", func(b *testing.B) {
		s := NewServer()
		r := s.Route("/")
		r.GET("/items/{id:[0-9]+}", benchmarkEmptyHandler)
		r.GET("/items/{slug:[a-z]+}", benchmarkEmptyHandler)
		runBench(b, s, http.MethodGet, "/items/hello", 204)
	})
	b.Run("regex-all-miss-404", func(b *testing.B) {
		s := NewServer()
		r := s.Route("/")
		r.GET("/items/{id:[0-9]+}", benchmarkEmptyHandler)
		r.GET("/items/{slug:[a-z]+}", benchmarkEmptyHandler)
		runBench(b, s, http.MethodGet, "/items/bad-123", 404)
	})
}
