package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apus-run/spine/v3/transport"
)

func TestNativeRoutingAndActions(t *testing.T) {
	srv := NewServer()
	r := srv.Route("/")

	r.GET("/v1/users/{id}", func(c Context) error {
		return c.String(200, "user:"+c.Request().PathValue("id"))
	})
	r.GET("/v1/messages/{rest...}", func(c Context) error {
		return c.String(200, "msg:"+c.Request().PathValue("rest"))
	})
	r.HandleAction("POST", "/v1/books/{p0}", "publish", "/v1/{name=books/*}:publish", func(c Context) error {
		tr, _ := transport.FromServerContext(c)
		return c.String(200, "pub:"+c.Request().PathValue("p0")+"|"+tr.(Transporter).PathTemplate())
	})
	r.HandleAction("POST", "/v1/books/{p0}", "archive", "/v1/{name=books/*}:archive", func(c Context) error {
		return c.String(200, "arc:"+c.Request().PathValue("p0"))
	})
	r.HandleAction("POST", "/v1/books/{p0}", "", "/v1/{name=books/*}", func(c Context) error {
		return c.String(200, "plain:"+c.Request().PathValue("p0"))
	})

	for _, tc := range []struct {
		method, path, body string
		code               int
	}{
		{"GET", "/v1/users/42", "user:42", 200},
		{"GET", "/v1/users/a%2Fb", "user:a/b", 200},
		{"GET", "/v1/messages/a/b/c", "msg:a/b/c", 200},
		{"POST", "/v1/books/42:publish", "pub:42|/v1/{name=books/*}:publish", 200},
		{"POST", "/v1/books/42:archive", "arc:42", 200},
		{"POST", "/v1/books/42", "plain:42", 200},
		{"POST", "/v1/books/42:unknown", "", 404},
		{"DELETE", "/v1/users/42", "", 405},
	} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || (tc.code == 200 && w.Body.String() != tc.body) {
			t.Errorf("%s %s: got %d %q want %d %q", tc.method, tc.path, w.Code, w.Body.String(), tc.code, tc.body)
		}
	}
}

func TestPlainAndActionCoexistence(t *testing.T) {
	// Plain registered first, then action with different wildcard name.
	srv1 := NewServer()
	r1 := srv1.Route("/")
	r1.POST("/v1/books/{id}", func(c Context) error {
		return c.String(200, "plain:"+c.Request().PathValue("id"))
	})
	r1.HandleAction("POST", "/v1/books/{p0}", "publish", "/v1/{name=books/*}:publish", func(c Context) error {
		return c.String(200, "pub:"+c.Request().PathValue("p0"))
	})

	// Action registered first, then plain with different wildcard name.
	srv2 := NewServer()
	r2 := srv2.Route("/")
	r2.HandleAction("POST", "/v1/books/{id}", "publish", "/v1/books/{id}:publish", func(c Context) error {
		return c.String(200, "pub:"+c.Request().PathValue("id"))
	})
	r2.HandleAction("POST", "/v1/books/{p0}", "archive", "/v1/{name=books/*}:archive", func(c Context) error {
		return c.String(200, "arc:"+c.Request().PathValue("p0"))
	})
	r2.POST("/v1/books/{book_id}", func(c Context) error {
		return c.String(200, "plain:"+c.Request().PathValue("book_id"))
	})

	for name, srv := range map[string]*Server{"plain-first": srv1, "action-first": srv2} {
		for _, tc := range []struct {
			path, body string
			code       int
		}{
			{"/v1/books/42", "plain:42", 200},
			{"/v1/books/42:publish", "pub:42", 200},
			{"/v1/books/42:unknown", "", 404},
		} {
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, httptest.NewRequest("POST", tc.path, nil))
			if w.Code != tc.code || (tc.code == 200 && w.Body.String() != tc.body) {
				t.Errorf("%s %s: got %d %q want %d %q", name, tc.path, w.Code, w.Body.String(), tc.code, tc.body)
			}
		}
	}
	w := httptest.NewRecorder()
	srv2.ServeHTTP(w, httptest.NewRequest("POST", "/v1/books/42:archive", nil))
	if w.Code != 200 || w.Body.String() != "arc:42" {
		t.Errorf("action-first archive: got %d %q", w.Code, w.Body.String())
	}
}

func TestFreezeOnStart(t *testing.T) {
	srv := NewServer()
	srv.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest("GET", "/ok", nil))
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic when registering route after server started")
		}
	}()
	srv.HandleFunc("/late", func(http.ResponseWriter, *http.Request) {})
}

func TestWithGRPCSinglePortDispatch(t *testing.T) {
	grpcCalled := false
	grpcStub := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		grpcCalled = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("grpc-ok"))
	})

	srv := NewServer(WithGRPC(grpcStub))
	for _, mediaType := range []string{"application/grpc-web+json", "application/grpc-web-text+proto"} {
		srv.HandleHeader("Content-Type", mediaType, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	}
	srv.Route("/").GET("/ping", func(c Context) error {
		return c.String(200, "http-ok")
	})

	if srv.Server.Protocols == nil || !srv.Server.Protocols.HTTP1() || !srv.Server.Protocols.HTTP2() || !srv.Server.Protocols.UnencryptedHTTP2() {
		t.Fatalf("expected HTTP1, HTTP2 and UnencryptedHTTP2 enabled on Protocols")
	}

	// Regular HTTP request goes to HTTP mux.
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest("GET", "/ping", nil))
	if w.Code != 200 || w.Body.String() != "http-ok" || grpcCalled {
		t.Fatalf("http path: code=%d body=%q grpcCalled=%v", w.Code, w.Body.String(), grpcCalled)
	}

	for _, tc := range []struct {
		contentType string
		major       int
		wantGRPC    bool
	}{
		{"application/grpc", 2, true}, {"application/grpc+proto", 2, true}, {"application/grpc; charset=utf-8", 2, true},
		{"application/grpc-web+json", 1, false}, {"application/grpc-web+json", 2, false}, {"application/grpc-web-text+proto", 2, false},
	} {
		req := httptest.NewRequest("POST", "/pkg.Svc/Method", nil)
		req.ProtoMajor = tc.major
		req.Header.Set("Content-Type", tc.contentType)
		grpcCalled = false
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if grpcCalled != tc.wantGRPC || w.Code != 200 {
			t.Errorf("HTTP/%d %s: gRPC=%v status=%d", tc.major, tc.contentType, grpcCalled, w.Code)
		}
	}
}

func TestSwappedWildcardRemapping(t *testing.T) {
	srv := NewServer()
	r := srv.Route("/")
	r.POST("/v1/{a}/{b}", func(c Context) error {
		return c.String(200, c.Request().PathValue("a")+"-"+c.Request().PathValue("b"))
	})
	r.HandleAction("POST", "/v1/{b}/{a}", "swap", "/v1/{b}/{a}:swap", func(c Context) error {
		return c.String(200, c.Request().PathValue("b")+"-"+c.Request().PathValue("a"))
	})

	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest("POST", "/v1/first/second:swap", nil))
	if w.Code != 200 || w.Body.String() != "first-second" {
		t.Fatalf("swapped wildcards: got %d %q want 200 %q", w.Code, w.Body.String(), "first-second")
	}
}

func TestRemappedVarsFollowSelectedRoute(t *testing.T) {
	for _, actionFirst := range []bool{true, false} {
		srv := NewServer()
		r := srv.Route("/")
		handler := func(name string) HandlerFunc {
			return func(c Context) error {
				// Vars and BindVars must both use the selected route's field names.
				vars := c.Vars()
				if len(vars) != 1 || vars.Get(name) != "42" {
					t.Errorf("vars for %s: %v", name, vars)
				}
				var v struct {
					ID   string `json:"id"`
					Book string `json:"book"`
				}
				if err := c.BindVars(&v); err != nil {
					return err
				}
				return c.String(200, v.ID+"|"+v.Book)
			}
		}
		action := func() { r.HandleAction("POST", "/books/{book}", "publish", "/books/{book}:publish", handler("book")) }
		plain := func() { r.POST("/books/{id}", handler("id")) }
		if actionFirst {
			action()
			plain()
		} else {
			plain()
			action()
		}
		for path, want := range map[string]string{"/books/42": "42|", "/books/42:publish": "|42"} {
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
			if w.Code != 200 || w.Body.String() != want {
				t.Fatalf("actionFirst=%t %s: %d %q", actionFirst, path, w.Code, w.Body.String())
			}
		}
	}
}

func TestRepeatedLegacyWildcard(t *testing.T) {
	srv := NewServer()
	srv.Route("/").GET("/from/{id}/to/{id}", func(c Context) error {
		return c.String(200, c.Vars().Get("id"))
	})
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest("GET", "/from/a/to/b", nil))
	if w.Code != 200 || w.Body.String() != "b" {
		t.Fatalf("status=%d id=%q", w.Code, w.Body.String())
	}
}

func TestVarsEditsReachBindings(t *testing.T) {
	srv := NewServer()
	r := srv.Route("/")
	handler := func(c Context) error {
		c.Vars().Set("id", "normalized")
		var v struct {
			ID string `json:"id"`
		}
		if err := c.BindVars(&v); err != nil {
			return err
		}
		return c.String(200, v.ID)
	}
	r.GET("/native/{id}", handler)
	r.HandleBindings("GET", "/compiled/{p0}", RouteBinding{
		Template: "/compiled/{id}", Bindings: []PathBinding{{Field: "id", Segments: []string{"*"}, Wildcards: []string{"p0"}}}, Handler: handler,
	})
	for _, path := range []string{"/native/42", "/compiled/42"} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || w.Body.String() != "normalized" {
			t.Errorf("%s: %d %q", path, w.Code, w.Body.String())
		}
	}
}

func TestRejectedExactRoutesDoNotRedirect(t *testing.T) {
	for _, custom := range []bool{false, true} {
		s := NewServer()
		if custom {
			s = NewServer(NotFoundHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("rejected")) })))
		}
		for _, p := range []string{"/items/{id:[0-9]+}", "/items/{id:[0-9]+}/"} {
			s.Route("/").GET(p, func(c Context) error { return c.String(200, "ok") })
		}
		for _, p := range []string{"/items/no", "/items/no/"} {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
			if w.Code != 404 || w.Header().Get("Location") != "" || (custom && w.Body.String() != "rejected") {
				t.Errorf("custom=%t %s: %d %q %q", custom, p, w.Code, w.Header().Get("Location"), w.Body.String())
			}
		}
	}
}

func TestNestedServerVarsBelongToSelectedRoute(t *testing.T) {
	for _, readOuterFirst := range []bool{true, false} {
		outer, inner := NewServer(), NewServer()
		inner.Route("/").GET("/books/{inner}", func(c Context) error {
			vars := c.Vars()
			if len(vars) != 1 || vars.Get("inner") != "42" {
				t.Errorf("inner vars: %v", vars)
			}
			vars.Set("inner", "updated")
			var bound struct {
				Inner string `json:"inner"`
			}
			if err := c.BindVars(&bound); err != nil {
				return err
			}
			return c.String(200, bound.Inner)
		})
		outer.Route("/").GET("/books/{outer}", func(c Context) error {
			if readOuterFirst {
				c.Vars().Set("outer", "before")
			}
			inner.ServeHTTP(c.Response(), c.Request())
			want := "42"
			if readOuterFirst {
				want = "before"
			}
			if vars := c.Vars(); len(vars) != 1 || vars.Get("outer") != want {
				t.Errorf("outer vars after forwarding: %v", vars)
			}
			return nil
		})
		w := httptest.NewRecorder()
		outer.ServeHTTP(w, httptest.NewRequest("GET", "/books/42", nil))
		if w.Code != 200 || w.Body.String() != "updated" {
			t.Fatalf("readOuterFirst=%t: %d %q", readOuterFirst, w.Code, w.Body.String())
		}
	}
}

func TestGlobalFilterRunsBeforeProtocolDispatch(t *testing.T) {
	for _, mediaType := range []string{"application/json", "application/grpc", "application/grpc-web+json"} {
		for _, reject := range []bool{false, true} {
			filters, httpCalls, grpcCalls := 0, 0, 0
			srv := NewServer(Filter(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					filters++
					w.Header().Set("X-Trace", "filter")
					if reject {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					next.ServeHTTP(w, r)
				})
			}), WithGRPC(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				grpcCalls++
				if _, hasDeadline := r.Context().Deadline(); hasDeadline {
					t.Error("HTTP timeout applied to native gRPC")
				}
				w.WriteHeader(http.StatusNoContent)
			})))
			srv.HandleFunc("/test", func(w http.ResponseWriter, _ *http.Request) { httpCalls++; w.WriteHeader(http.StatusNoContent) })
			req := httptest.NewRequest("POST", "/test", nil)
			req.ProtoMajor = 2
			req.Header.Set("Content-Type", mediaType)
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, req)
			wantStatus, wantHTTP, wantGRPC := http.StatusForbidden, 0, 0
			if !reject {
				wantStatus = http.StatusNoContent
				if mediaType == "application/grpc" {
					wantGRPC = 1
				} else {
					wantHTTP = 1
				}
			}
			if filters != 1 || w.Header().Get("X-Trace") != "filter" || w.Code != wantStatus || httpCalls != wantHTTP || grpcCalls != wantGRPC {
				t.Errorf("type=%s reject=%t: filters=%d status=%d trace=%q HTTP=%d gRPC=%d", mediaType, reject, filters, w.Code, w.Header().Get("X-Trace"), httpCalls, grpcCalls)
			}
		}
	}
}

func TestNestedServerRequestHeaders(t *testing.T) {
	outer, inner := NewServer(), NewServer()
	inner.Route("/").GET("/test", func(c Context) error {
		tr, _ := transport.FromServerContext(c)
		c.Header().Set("X-Phase", "handler")
		if got := tr.RequestHeader().Get("X-Phase"); got != "handler" {
			t.Errorf("transport after handler write: %q", got)
		}
		tr.RequestHeader().Set("X-Phase", "transport")
		return c.String(200, c.Header().Get("X-Phase"))
	})
	outer.Route("/").GET("/test", func(c Context) error {
		c.Header().Set("X-Phase", "outer")
		inner.ServeHTTP(c.Response(), c.Request())
		if got := c.Header().Get("X-Phase"); got != "outer" {
			t.Errorf("outer header after forwarding: %q", got)
		}
		return nil
	})
	w := httptest.NewRecorder()
	outer.ServeHTTP(w, httptest.NewRequest("GET", "/test", nil))
	if w.Code != 200 || w.Body.String() != "transport" {
		t.Fatalf("inner response: %d %q", w.Code, w.Body.String())
	}
}
