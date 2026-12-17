package http

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type benchmarkWriter struct {
	header http.Header
	status int
}

func (w *benchmarkWriter) Header() http.Header         { return w.header }
func (w *benchmarkWriter) WriteHeader(code int)        { w.status = code }
func (w *benchmarkWriter) Write(p []byte) (int, error) { return len(p), nil }

func benchmarkDispatch(b *testing.B, s *Server, method, path string, status int) {
	req := httptest.NewRequest(method, path, nil)
	w := &benchmarkWriter{header: make(http.Header)}
	b.ReportAllocs()
	for b.Loop() {
		w.status = 200
		s.ServeHTTP(w, req)
		if w.status != status {
			b.Fatalf("%s %s: status %d, want %d", method, path, w.status, status)
		}
	}
}

// Keep the number of routes constant and vary the wildcard positions.
// The hit is deliberately registered last. The miss has no matching prefix.
func BenchmarkRouteShapes(b *testing.B) {
	const routeCount = 128
	for _, shapes := range []int{1, 16, 64, 128} {
		srv := NewServer()
		r := srv.Route("/")
		var target string
		for i := range routeCount {
			pattern := fmt.Sprintf("/api/r%d", i)
			target = pattern
			for j := range 7 {
				if (i%shapes)&(1<<j) != 0 {
					pattern += fmt.Sprintf("/{id%d}", j)
				} else {
					pattern += "/foo"
				}
				target += "/foo"
			}
			r.GET(pattern, func(c Context) error { c.Response().WriteHeader(204); return nil })
		}
		b.Run(fmt.Sprintf("hit/%d", shapes), func(b *testing.B) { benchmarkDispatch(b, srv, "GET", target, 204) })
		b.Run(fmt.Sprintf("miss/%d", shapes), func(b *testing.B) { benchmarkDispatch(b, srv, "GET", "/absent/x", 404) })
	}
}

func BenchmarkRouteCandidates(b *testing.B) {
	s := NewServer()
	r := s.Route("/")
	h := func(c Context) error { c.Response().WriteHeader(204); return nil }
	for i := range 128 {
		r.GET(fmt.Sprintf("/api/b%d/{code:[a-z]+}", i), h)
		r.POST(fmt.Sprintf("/api/b%d/{id}", i), h)
	}
	r.GET("/api/b127/{id:[0-9]+}", h)
	r.HandleAction("POST", "/books/{id}", "publish", "/books/{id}:publish", h)
	for _, tc := range []struct {
		name, method, path string
		status             int
	}{
		{"regex-fallback", "GET", "/api/b127/42", 204},
		{"method-miss", "PUT", "/api/b127/42", 405},
		{"action", "POST", "/books/42:publish", 204},
		{"action-miss", "POST", "/books/42:other", 404},
	} {
		b.Run(tc.name, func(b *testing.B) { benchmarkDispatch(b, s, tc.method, tc.path, tc.status) })
	}
}

// Every rule shares a dynamic tenant segment. Only the literal after it
// distinguishes the resources. Exercise the last candidate and a deep miss.
func BenchmarkSharedRegexPrefix(b *testing.B) {
	for _, count := range []int{16, 128, 1024} {
		s := NewServer()
		r := s.Route("/")
		for i := range count {
			pattern := fmt.Sprintf("/api/{tenant:[a-z]+}/r%d/{id:[0-9]+}", i)
			r.GET(pattern, benchmarkNoContent)
		}
		target := fmt.Sprintf("/api/acme/r%d/42", count-1)
		b.Run(fmt.Sprintf("last/%d", count), func(b *testing.B) { benchmarkDispatch(b, s, "GET", target, 204) })
		b.Run(fmt.Sprintf("miss/%d", count), func(b *testing.B) { benchmarkDispatch(b, s, "GET", target+"/none", 404) })
	}
}

func benchmarkNoContent(c Context) error {
	c.Response().WriteHeader(http.StatusNoContent)
	return nil
}

// All ten segments match both the literal and the wildcard branches. Test
// both branch orders, including a miss after the last common segment.
func BenchmarkOverlappingRoutes(b *testing.B) {
	const depth = 10
	target := "/api" + strings.Repeat("/a", depth) + "/item"
	for _, count := range []int{16, 128, 1024} {
		for _, first := range []string{"literal", "wildcard"} {
			s := NewServer()
			r := s.Route("/")
			for i := range count {
				mask := i
				if first == "wildcard" {
					mask = count - i - 1
				}
				p := "/api"
				for j := range depth {
					if mask&(1<<j) == 0 {
						p += "/a"
					} else {
						p += fmt.Sprintf("/{p%d}", j)
					}
				}
				r.GET(p+"/item", benchmarkNoContent)
			}
			b.Run(fmt.Sprintf("%s/%d", first, count), func(b *testing.B) { benchmarkDispatch(b, s, "GET", target, 204) })
			if first == "literal" {
				other := strings.TrimSuffix(target, "item") + "other"
				b.Run(fmt.Sprintf("sibling/%d", count), func(b *testing.B) { benchmarkDispatch(b, s, "GET", other, 404) })
				b.Run(fmt.Sprintf("miss/%d", count), func(b *testing.B) { benchmarkDispatch(b, s, "GET", target+"/none", 404) })
			}
		}
	}
}
