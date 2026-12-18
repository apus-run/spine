package http

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

// Verification 3.1: Real file serving via fstest.MapFS mounted on HandlePrefix.
func TestVerification3_FilesWithMapFS(t *testing.T) {
	fsys := fstest.MapFS{
		"public/hello.txt":      {Data: []byte("hello world 0123456789")},
		"public/sub/index.html": {Data: []byte("<h1>sub</h1>")},
		"secret/file.txt":       {Data: []byte("top-secret")},
	}
	publicFS, err := fs.Sub(fsys, "public")
	if err != nil {
		t.Fatal(err)
	}

	var filterHit bool
	s := NewServer(
		Filter(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/assets/") {
					filterHit = true
				}
				next.ServeHTTP(w, r)
			})
		}),
		NotFoundHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("custom-404"))
		})),
	)
	s.HandlePrefix("/assets/", http.StripPrefix("/assets/", http.FileServerFS(publicFS)))

	// 1. Existing file returns 200 and exact content + filter runs.
	filterHit = false
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/assets/hello.txt", nil))
	if w.Code != 200 || w.Body.String() != "hello world 0123456789" || !filterHit {
		t.Fatalf("existing file: code=%d body=%q filter=%v", w.Code, w.Body.String(), filterHit)
	}

	// 2. Range request returns 206 Partial Content.
	req := httptest.NewRequest(http.MethodGet, "/assets/hello.txt", nil)
	req.Header.Set("Range", "bytes=0-4")
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusPartialContent || w.Body.String() != "hello" {
		t.Fatalf("range request: code=%d body=%q", w.Code, w.Body.String())
	}

	// 3. index.html redirect preserves /assets/ prefix.
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/assets/sub/index.html", nil))
	if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "./" {
		t.Fatalf("index.html redirect: code=%d loc=%q", w.Code, w.Header().Get("Location"))
	}

	// 4. Path traversal attempts must not escape fs.FS.
	for _, p := range []string{"/assets/../secret/file.txt", "/assets/%2e%2e/secret/file.txt", `/assets/..\secret\file.txt`} {
		w = httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		if w.Code == 200 && strings.Contains(w.Body.String(), "top-secret") {
			t.Fatalf("traversal leaked secret on %q", p)
		}
	}

	// 5. Missing route outside /assets hits custom NotFoundHandler.
	w = httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/missing", nil))
	if w.Code != 404 || w.Body.String() != "custom-404" {
		t.Fatalf("missing outside prefix: code=%d body=%q", w.Code, w.Body.String())
	}
}

// Verification 3.2: Guard failure (404) vs Method mismatch (405 + Allow) boundary.
func TestVerification3_GuardVs405Boundary(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	r.GET("/users/{id:[0-9]+}", func(c Context) error { return c.String(200, "get-num:"+c.Vars().Get("id")) })
	r.POST("/users/{slug:[a-z]+}", func(c Context) error { return c.String(200, "post-alpha:"+c.Vars().Get("slug")) })
	r.POST("/only-post/{id}", func(c Context) error { return c.String(200, "post") })

	for _, tc := range []struct {
		method, path string
		code         int
		allow        string
	}{
		{"GET", "/users/123", 200, ""},
		{"GET", "/users/abc", 405, "POST"},
		{"GET", "/users/abc-123", 404, ""},
		{"POST", "/users/abc", 200, ""},
		{"POST", "/users/123", 405, "GET, HEAD"},
		{"DELETE", "/users/123", 405, "GET, HEAD"},
		{"DELETE", "/users/abc", 405, "POST"},
		{"DELETE", "/users/abc-123", 404, ""},
		{"GET", "/only-post/42", 405, "POST"},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || w.Header().Get("Allow") != tc.allow {
			t.Errorf("%s %s: got %d Allow=%q, want %d Allow=%q", tc.method, tc.path, w.Code, w.Header().Get("Allow"), tc.code, tc.allow)
		}
	}
}

// Verification 3.3: 1000-goroutine concurrent same-shape requests under -race.
func TestVerification3_ConcurrentSameShapeRequests(t *testing.T) {
	s := NewServer()
	r := s.Route("/")
	r.GET("/items/{id:[0-9]+}", func(c Context) error {
		return c.String(200, "num:"+c.Vars().Get("id"))
	})
	r.GET("/items/{slug:[a-z]+}", func(c Context) error {
		return c.String(200, "alpha:"+c.Vars().Get("slug"))
	})

	const workers = 1000
	var wg sync.WaitGroup
	wg.Add(workers)
	errCh := make(chan string, workers)
	for i := range workers {
		go func(id int) {
			defer wg.Done()
			var path, want string
			if id%2 == 0 {
				path = fmt.Sprintf("/items/%d", id)
				want = fmt.Sprintf("num:%d", id)
			} else {
				slug := fmt.Sprintf("item%c%c", 'a'+rune(id%26), 'a'+rune((id/26)%26))
				path = "/items/" + slug
				want = "alpha:" + slug
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != 200 || w.Body.String() != want {
				errCh <- fmt.Sprintf("%s: got %d %q, want 200 %q", path, w.Code, w.Body.String(), want)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
}

// Verification 3.3b: Concurrent first requests freeze cleanly without race.
func TestVerification3_ConcurrentFreeze(t *testing.T) {
	s := NewServer()
	s.Route("/").GET("/ping", func(c Context) error { return c.String(200, "pong") })

	const goroutines = 64
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for range goroutines {
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ping", nil))
			if w.Code != 200 {
				t.Errorf("unexpected status %d", w.Code)
			}
		}()
	}
	wg.Wait()

	defer func() {
		if recover() == nil {
			t.Fatal("expected panic registering after concurrent serve froze server")
		}
	}()
	s.Route("/").GET("/late", func(Context) error { return nil })
}
