package http

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// Verification 1: Differential Fuzzing against native net/http.ServeMux.
// For any guardless route table, spine.Server (with StrictSlash(false)) must
// agree with a flat http.ServeMux oracle on registration conflicts, matched
// route index, all PathValue names/values, status codes, Location, and Allow.
func FuzzServeMuxParity(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11})
	f.Add([]byte{1, 0, 3, 2, 5, 4, 7, 6, 9, 8, 11, 10})
	f.Add([]byte{2, 2, 4, 1, 0, 5, 3, 7, 1, 6, 2, 0})

	methods := []string{"GET", "POST", ""}
	hosts := []string{"", "h1.test"}
	segs := []string{"a", "users", "{x}", "{y}"}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 6 {
			return
		}
		b := byteCursor{data: data}
		routeCount := 1 + int(b.next()%5)

		type routeDef struct {
			method   string
			host     string
			prefix   string
			rel      string
			fullPath string
			muxPat   string
			params   []string
		}

		var defs []routeDef
		for range routeCount {
			method := methods[int(b.next())%len(methods)]
			host := hosts[int(b.next())%len(hosts)]
			segCount := 1 + int(b.next()%3)
			var parts []string
			var params []string
			usedParam := map[string]bool{}
			for j := range segCount {
				s := segs[int(b.next())%len(segs)]
				if strings.HasPrefix(s, "{") {
					name := s[1 : len(s)-1]
					if usedParam[name] {
						s = "lit"
					} else {
						usedParam[name] = true
						params = append(params, name)
					}
				}
				if j == segCount-1 && b.next()%5 == 0 {
					if !usedParam["rest"] {
						s = "{rest...}"
						params = append(params, "rest")
					}
				}
				parts = append(parts, s)
			}
			fullPath := "/" + strings.Join(parts, "/")
			trailingSlash := !strings.HasSuffix(fullPath, "...}") && b.next()%4 == 0
			if trailingSlash {
				fullPath += "/"
			}
			// Split into group prefix + rel when host is empty.
			prefix, rel := "/", fullPath
			if host == "" && len(parts) > 1 && b.next()%2 == 0 {
				split := 1 + int(b.next()%(byte(len(parts)-1)))
				prefix = "/" + strings.Join(parts[:split], "/")
				rel = "/" + strings.Join(parts[split:], "/")
				if trailingSlash {
					rel += "/"
				}
			}
			muxPath := fullPath
			if trailingSlash {
				muxPath = fullPath + "{$}"
			}
			if host != "" {
				fullPath = host + fullPath
				muxPath = host + muxPath
				prefix, rel = "", fullPath
			}
			muxPat := muxPath
			if method != "" {
				muxPat = method + " " + muxPath
			}
			defs = append(defs, routeDef{
				method: method, host: host, prefix: prefix, rel: rel,
				fullPath: fullPath, muxPat: muxPat, params: params,
			})
		}

		// Register on native ServeMux oracle.
		oracle := http.NewServeMux()
		oraclePanicked := false
		for i, d := range defs {
			idx := i + 1
			params := d.params
			func() {
				defer func() {
					if recover() != nil {
						oraclePanicked = true
					}
				}()
				oracle.HandleFunc(d.muxPat, func(w http.ResponseWriter, r *http.Request) {
					var sb strings.Builder
					fmt.Fprintf(&sb, "%d", idx)
					for _, p := range params {
						fmt.Fprintf(&sb, "|%s=%s", p, r.PathValue(p))
					}
					_, _ = w.Write([]byte(sb.String()))
				})
			}()
			if oraclePanicked {
				break
			}
		}

		// Register on spine.Server (StrictSlash(false) to match stdlib behavior).
		srv := NewServer(StrictSlash(false))
		spinePanicked := false
		for i, d := range defs {
			idx := i + 1
			params := d.params
			m := d.method
			if m == "" {
				m = "*"
			}
			func() {
				defer func() {
					if recover() != nil {
						spinePanicked = true
					}
				}()
				if d.host != "" {
					srv.Route("").Handle(m, d.fullPath, func(c Context) error {
						var sb strings.Builder
						fmt.Fprintf(&sb, "%d", idx)
						for _, p := range params {
							fmt.Fprintf(&sb, "|%s=%s", p, c.Request().PathValue(p))
						}
						return c.String(200, sb.String())
					})
				} else {
					srv.Route(d.prefix).Handle(m, d.rel, func(c Context) error {
						var sb strings.Builder
						fmt.Fprintf(&sb, "%d", idx)
						for _, p := range params {
							fmt.Fprintf(&sb, "|%s=%s", p, c.Request().PathValue(p))
						}
						return c.String(200, sb.String())
					})
				}
			}()
			if spinePanicked {
				break
			}
		}

		// Skip duplicate-shape tables (spine deliberately keeps first registration
		// for structurally identical routes per TestProbeB7).
		if oraclePanicked && !spinePanicked {
			return
		}
		if !oraclePanicked && spinePanicked {
			t.Fatalf("native ServeMux accepted table but spine panicked: %+v", defs)
		}
		if oraclePanicked {
			return
		}

		// Probe requests derived from table + mutations.
		probeMethods := []string{"GET", "POST", "HEAD", "OPTIONS", "PUT"}
		probePaths := []string{"/a", "/users/1", "/a/b/c", "/users/a%2Fb", "/a//b", "/a/./b", "/a/"}
		for _, d := range defs {
			p := d.fullPath
			if d.host != "" {
				p = strings.TrimPrefix(p, d.host)
			}
			p = strings.ReplaceAll(p, "{x}", "42")
			p = strings.ReplaceAll(p, "{y}", "abc")
			p = strings.ReplaceAll(p, "{rest...}", "p/q")
			probePaths = append(probePaths, p)
		}

		for _, pm := range probeMethods {
			for _, pp := range probePaths {
				for _, ph := range []string{"example.com", "h1.test"} {
					req1 := httptest.NewRequest(pm, "http://"+ph+pp, nil)
					w1 := httptest.NewRecorder()
					oracle.ServeHTTP(w1, req1)

					req2 := httptest.NewRequest(pm, "http://"+ph+pp, nil)
					w2 := httptest.NewRecorder()
					srv.ServeHTTP(w2, req2)

					// Spine normalizes framework 307/308 redirects to 301.
					code1, code2 := w1.Code, w2.Code
					if (code1 == http.StatusTemporaryRedirect || code1 == http.StatusPermanentRedirect) && code2 == http.StatusMovedPermanently {
						code1 = code2
					}
					if code1 != code2 {
						t.Fatalf("%s %s%s: status oracle=%d spine=%d", pm, ph, pp, w1.Code, w2.Code)
					}
					if w1.Header().Get("Location") != w2.Header().Get("Location") {
						t.Fatalf("%s %s%s: Location oracle=%q spine=%q", pm, ph, pp, w1.Header().Get("Location"), w2.Header().Get("Location"))
					}
					if code1 == http.StatusMethodNotAllowed && w1.Header().Get("Allow") != w2.Header().Get("Allow") {
						t.Fatalf("%s %s%s: Allow oracle=%q spine=%q", pm, ph, pp, w1.Header().Get("Allow"), w2.Header().Get("Allow"))
					}
					if code1 == http.StatusOK && pm != http.MethodHead && w1.Body.String() != w2.Body.String() {
						t.Fatalf("%s %s%s: body oracle=%q spine=%q", pm, ph, pp, w1.Body.String(), w2.Body.String())
					}
				}
			}
		}
	})
}

// Verification 2: Reference Model + Fuzz for Same-Shape Fallback.
// Verifies matched index, own param names, zero sibling param leakage, zero
// side-effects on failed guards, custom 404, and middleware isolation.
func FuzzSlotFallback(f *testing.F) {
	f.Add("42", "abc")
	f.Add("abc", "42")
	f.Add("deadbeef", "99")
	f.Add("hello-world", "x")
	f.Add("中文", "123")

	type cand struct {
		p1, p2 string
		re1    string
		re2    string
	}
	candidates := []cand{
		{"a", "b", `[0-9]+`, `[a-z]+`},
		{"b", "a", `[a-f]+`, `[0-9]+`},
		{"x", "y", `[a-z]+`, `[a-z]+`},
	}

	s := NewServer(NotFoundHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("custom-404"))
	})))

	filterHits := make([]int, len(candidates))
	for i, c := range candidates {
		idx := i
		p1, p2 := c.p1, c.p2
		otherNames := []string{"a", "b", "x", "y"}
		tpl := fmt.Sprintf("/pair/{%s:%s}/{%s:%s}", p1, c.re1, p2, c.re2)
		s.Route("/", func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				filterHits[idx]++
				next.ServeHTTP(w, r)
			})
		}).GET(tpl, func(ctx Context) error {
			// Verify no sibling-exclusive param leaked into Vars or PathValue.
			for _, other := range otherNames {
				if other != p1 && other != p2 {
					if got := ctx.Vars().Get(other); got != "" {
						return fmt.Errorf("leaked sibling var %q=%q", other, got)
					}
					if got := ctx.Request().PathValue(other); got != "" {
						return fmt.Errorf("leaked sibling PathValue %q=%q", other, got)
					}
				}
			}
			return ctx.String(200, fmt.Sprintf("%d|%s=%s|%s=%s", idx+1, p1, ctx.Vars().Get(p1), p2, ctx.Vars().Get(p2)))
		})
	}

	// Reference linear model.
	compiled := make([]struct{ r1, r2 *regexp.Regexp }, len(candidates))
	for i, c := range candidates {
		compiled[i].r1 = regexp.MustCompile("^" + c.re1 + "$")
		compiled[i].r2 = regexp.MustCompile("^" + c.re2 + "$")
	}

	f.Fuzz(func(t *testing.T, v1, v2 string) {
		if v1 == "" || v2 == "" || v1 == "." || v1 == ".." || v2 == "." || v2 == ".." || strings.Contains(v1, "/") || strings.Contains(v2, "/") {
			return
		}
		for i := range filterHits {
			filterHits[i] = 0
		}
		wantIdx := 0
		for i, cr := range compiled {
			if cr.r1.MatchString(v1) && cr.r2.MatchString(v2) {
				wantIdx = i + 1
				break
			}
		}

		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/pair/"+url.PathEscape(v1)+"/"+url.PathEscape(v2), nil))

		if wantIdx == 0 {
			if w.Code != 404 || w.Body.String() != "custom-404" {
				t.Fatalf("/pair/%s/%s: got %d %q, want 404 custom-404", v1, v2, w.Code, w.Body.String())
			}
			for i, hits := range filterHits {
				if hits != 0 {
					t.Fatalf("filter %d ran %d times on 404", i, hits)
				}
			}
			return
		}

		c := candidates[wantIdx-1]
		wantBody := fmt.Sprintf("%d|%s=%s|%s=%s", wantIdx, c.p1, v1, c.p2, v2)
		if w.Code != 200 || w.Body.String() != wantBody {
			t.Fatalf("/pair/%s/%s: got %d %q, want 200 %q", v1, v2, w.Code, w.Body.String(), wantBody)
		}
		for i, hits := range filterHits {
			want := 0
			if i == wantIdx-1 {
				want = 1
			}
			if hits != want {
				t.Fatalf("filter %d hits=%d, want %d", i, hits, want)
			}
		}
	})
}

type byteCursor struct {
	data []byte
	pos  int
}

func (c *byteCursor) next() byte {
	v := c.data[c.pos%len(c.data)]
	c.pos++
	return v
}
