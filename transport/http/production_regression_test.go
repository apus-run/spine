package http

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"reflect"
	"testing"
)

func TestProductionInformationalResponse(t *testing.T) {
	s := NewServer()
	s.HandleFunc("/hints", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(103)
		w.WriteHeader(103)
		w.WriteHeader(201)
		_, _ = w.Write([]byte("created"))
	})
	ts := httptest.NewServer(s)
	defer ts.Close()
	var hints []int
	req, _ := http.NewRequest("GET", ts.URL+"/hints", nil)
	trace := &httptrace.ClientTrace{Got1xxResponse: func(code int, _ textproto.MIMEHeader) error {
		hints = append(hints, code)
		return nil
	}}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 201 || string(body) != "created" || !reflect.DeepEqual(hints, []int{103, 103}) {
		t.Fatalf("final=%d body=%q hints=%v", resp.StatusCode, body, hints)
	}
}

func TestProductionPathPrefixWithoutLeadingSlash(t *testing.T) {
	s := NewServer(PathPrefix("api"))
	s.Route("/").GET("/ping", func(c Context) error { return c.String(200, "pong") })
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/api/ping", nil))
	if w.Code != 200 || w.Body.String() != "pong" {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
}

func TestProductionActionMissUsesNotFoundHandler(t *testing.T) {
	var seenPattern string
	s := NewServer(NotFoundHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPattern = r.Pattern
		_, _ = w.Write([]byte("custom-404"))
	})))
	s.Route("/").HandleAction("POST", "/books/{id}", "publish", "/books/{id}:publish", func(c Context) error {
		return c.String(200, "ok")
	})
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", "/books/42:unknown", nil))
	if w.Code != 404 || w.Body.String() != "custom-404" || seenPattern != "" {
		t.Fatalf("code=%d body=%q pattern=%q", w.Code, w.Body.String(), seenPattern)
	}
}

func TestProductionStrictSlashAction(t *testing.T) {
	s := NewServer(StrictSlash(true))
	s.Route("/").HandleAction("POST", "/books/{id}", "publish", "/books/{id}:publish", func(c Context) error {
		return c.String(200, c.Request().PathValue("id"))
	})
	for _, tc := range []struct {
		path, loc string
		code      int
	}{
		{"/books/42:publish/", "/books/42:publish", 301},
		{"/books/42:unknown/", "", 404},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("POST", tc.path, nil))
		if w.Code != tc.code || w.Header().Get("Location") != tc.loc {
			t.Errorf("%s: got %d %q want %d %q", tc.path, w.Code, w.Header().Get("Location"), tc.code, tc.loc)
		}
	}
}

type countingHeaderWriter struct {
	*httptest.ResponseRecorder
	writeHeaderCalls int
}

func (w *countingHeaderWriter) WriteHeader(code int) {
	w.writeHeaderCalls++
	w.ResponseRecorder.WriteHeader(code)
}

func TestProductionResponseWriterSingleWriteHeader(t *testing.T) {
	s := NewServer(ResponseEncoder(func(w http.ResponseWriter, _ *http.Request, _ any) error {
		if _, err := w.Write([]byte("part1-")); err != nil {
			return err
		}
		_, err := w.Write([]byte("part2"))
		return err
	}))
	s.Route("/").GET("/multi", func(c Context) error { return c.Result(201, "ignored") })
	cw := &countingHeaderWriter{ResponseRecorder: httptest.NewRecorder()}
	s.ServeHTTP(cw, httptest.NewRequest("GET", "/multi", nil))
	if cw.Code != 201 || cw.Body.String() != "part1-part2" || cw.writeHeaderCalls != 1 {
		t.Fatalf("code=%d body=%q writeHeaderCalls=%d", cw.Code, cw.Body.String(), cw.writeHeaderCalls)
	}
}

func TestCustomErrorFlushPreservesStatus(t *testing.T) {
	custom := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
			return
		}
		_, _ = io.WriteString(w, "custom")
	})
	s := NewServer(NotFoundHandler(custom), MethodNotAllowedHandler(custom))
	s.Route("/").GET("/books", func(Context) error { return nil })
	ts := httptest.NewServer(s)
	defer ts.Close()
	for _, tc := range []struct {
		path   string
		status int
		allow  string
	}{{"/absent", 404, ""}, {"/books", 405, "GET, HEAD"}} {
		resp, err := ts.Client().Post(ts.URL+tc.path, "text/plain", nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != tc.status || resp.Header.Get("Allow") != tc.allow || string(body) != "custom" {
			t.Errorf("%s: status=%d Allow=%q body=%q err=%v", tc.path, resp.StatusCode, resp.Header.Get("Allow"), body, err)
		}
	}
}
