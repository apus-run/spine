package http

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type realWorldRoute struct {
	method string
	path   string
}

// Standard GitHub v3 REST API route table (236 conflict-free routes adapted
// from go-http-routing-benchmark into Go 1.22+ ServeMux pattern syntax).
// The four inherently ambiguous GitHub v3 pairs under Go 1.22+ ServeMux
// (e.g. /issues/{number}/comments vs /issues/comments/{id}) are tested
// separately in TestVerification4_GitHubAPIAmbiguousPairs.
var githubAPIRoutes = []realWorldRoute{
	// OAuth Authorizations
	{"GET", "/authorizations"},
	{"GET", "/authorizations/{id}"},
	{"POST", "/authorizations"},
	{"PUT", "/authorizations/clients/{client_id}"},
	{"PATCH", "/authorizations/{id}"},
	{"DELETE", "/authorizations/{id}"},
	{"GET", "/applications/{client_id}/tokens/{access_token}"},
	{"DELETE", "/applications/{client_id}/tokens"},
	{"DELETE", "/applications/{client_id}/tokens/{access_token}"},

	// Activity
	{"GET", "/events"},
	{"GET", "/repos/{owner}/{repo}/events"},
	{"GET", "/networks/{owner}/{repo}/events"},
	{"GET", "/orgs/{org}/events"},
	{"GET", "/users/{user}/received_events"},
	{"GET", "/users/{user}/received_events/public"},
	{"GET", "/users/{user}/events"},
	{"GET", "/users/{user}/events/public"},
	{"GET", "/users/{user}/events/orgs/{org}"},
	{"GET", "/feeds"},
	{"GET", "/notifications"},
	{"GET", "/repos/{owner}/{repo}/notifications"},
	{"PUT", "/notifications"},
	{"PUT", "/repos/{owner}/{repo}/notifications"},
	{"GET", "/notifications/threads/{id}"},
	{"PATCH", "/notifications/threads/{id}"},
	{"GET", "/notifications/threads/{id}/subscription"},
	{"PUT", "/notifications/threads/{id}/subscription"},
	{"DELETE", "/notifications/threads/{id}/subscription"},
	{"GET", "/repos/{owner}/{repo}/stargazers"},
	{"GET", "/users/{user}/starred"},
	{"GET", "/user/starred"},
	{"GET", "/user/starred/{owner}/{repo}"},
	{"PUT", "/user/starred/{owner}/{repo}"},
	{"DELETE", "/user/starred/{owner}/{repo}"},
	{"GET", "/repos/{owner}/{repo}/subscribers"},
	{"GET", "/users/{user}/subscriptions"},
	{"GET", "/user/subscriptions"},
	{"GET", "/repos/{owner}/{repo}/subscription"},
	{"PUT", "/repos/{owner}/{repo}/subscription"},
	{"DELETE", "/repos/{owner}/{repo}/subscription"},
	{"GET", "/user/subscriptions/{owner}/{repo}"},
	{"PUT", "/user/subscriptions/{owner}/{repo}"},
	{"DELETE", "/user/subscriptions/{owner}/{repo}"},

	// Gists
	{"GET", "/users/{user}/gists"},
	{"GET", "/gists"},
	{"GET", "/gists/public"},
	{"GET", "/gists/starred"},
	{"GET", "/gists/{id}"},
	{"POST", "/gists"},
	{"PATCH", "/gists/{id}"},
	{"PUT", "/gists/{id}/star"},
	{"DELETE", "/gists/{id}/star"},
	{"GET", "/gists/{id}/star"},
	{"POST", "/gists/{id}/forks"},
	{"DELETE", "/gists/{id}"},

	// Git Data
	{"GET", "/repos/{owner}/{repo}/git/blobs/{sha}"},
	{"POST", "/repos/{owner}/{repo}/git/blobs"},
	{"GET", "/repos/{owner}/{repo}/git/commits/{sha}"},
	{"POST", "/repos/{owner}/{repo}/git/commits"},
	{"GET", "/repos/{owner}/{repo}/git/refs"},
	{"POST", "/repos/{owner}/{repo}/git/refs"},
	{"GET", "/repos/{owner}/{repo}/git/refs/{ref...}"},
	{"PATCH", "/repos/{owner}/{repo}/git/refs/{ref...}"},
	{"DELETE", "/repos/{owner}/{repo}/git/refs/{ref...}"},
	{"GET", "/repos/{owner}/{repo}/git/tags/{sha}"},
	{"POST", "/repos/{owner}/{repo}/git/tags"},
	{"GET", "/repos/{owner}/{repo}/git/trees/{sha}"},
	{"POST", "/repos/{owner}/{repo}/git/trees"},

	// Issues
	{"GET", "/issues"},
	{"GET", "/user/issues"},
	{"GET", "/orgs/{org}/issues"},
	{"GET", "/repos/{owner}/{repo}/issues"},
	{"GET", "/repos/{owner}/{repo}/issues/{number}"},
	{"POST", "/repos/{owner}/{repo}/issues"},
	{"PATCH", "/repos/{owner}/{repo}/issues/{number}"},
	{"GET", "/repos/{owner}/{repo}/assignees"},
	{"GET", "/repos/{owner}/{repo}/assignees/{assignee}"},
	{"GET", "/repos/{owner}/{repo}/issues/{number}/comments"},
	{"GET", "/repos/{owner}/{repo}/issues/comments"},
	{"POST", "/repos/{owner}/{repo}/issues/{number}/comments"},
	{"PATCH", "/repos/{owner}/{repo}/issues/comments/{id}"},
	{"GET", "/repos/{owner}/{repo}/issues/{number}/events"},
	{"GET", "/repos/{owner}/{repo}/issues/events"},
	{"GET", "/repos/{owner}/{repo}/labels"},
	{"GET", "/repos/{owner}/{repo}/labels/{name}"},
	{"POST", "/repos/{owner}/{repo}/labels"},
	{"PATCH", "/repos/{owner}/{repo}/labels/{name}"},
	{"DELETE", "/repos/{owner}/{repo}/labels/{name}"},
	{"GET", "/repos/{owner}/{repo}/issues/{number}/labels"},
	{"POST", "/repos/{owner}/{repo}/issues/{number}/labels"},
	{"DELETE", "/repos/{owner}/{repo}/issues/{number}/labels/{name}"},
	{"PUT", "/repos/{owner}/{repo}/issues/{number}/labels"},
	{"DELETE", "/repos/{owner}/{repo}/issues/{number}/labels"},
	{"GET", "/repos/{owner}/{repo}/milestones/{number}/labels"},
	{"GET", "/repos/{owner}/{repo}/milestones"},
	{"GET", "/repos/{owner}/{repo}/milestones/{number}"},
	{"POST", "/repos/{owner}/{repo}/milestones"},
	{"PATCH", "/repos/{owner}/{repo}/milestones/{number}"},
	{"DELETE", "/repos/{owner}/{repo}/milestones/{number}"},

	// Miscellaneous
	{"GET", "/emojis"},
	{"GET", "/gitignore/templates"},
	{"GET", "/gitignore/templates/{name}"},
	{"POST", "/markdown"},
	{"POST", "/markdown/raw"},
	{"GET", "/meta"},
	{"GET", "/rate_limit"},

	// Organizations
	{"GET", "/users/{user}/orgs"},
	{"GET", "/user/orgs"},
	{"GET", "/orgs/{org}"},
	{"PATCH", "/orgs/{org}"},
	{"GET", "/orgs/{org}/members"},
	{"GET", "/orgs/{org}/members/{user}"},
	{"DELETE", "/orgs/{org}/members/{user}"},
	{"GET", "/orgs/{org}/public_members"},
	{"GET", "/orgs/{org}/public_members/{user}"},
	{"PUT", "/orgs/{org}/public_members/{user}"},
	{"DELETE", "/orgs/{org}/public_members/{user}"},
	{"GET", "/orgs/{org}/teams"},
	{"GET", "/teams/{id}"},
	{"POST", "/orgs/{org}/teams"},
	{"PATCH", "/teams/{id}"},
	{"DELETE", "/teams/{id}"},
	{"GET", "/teams/{id}/members"},
	{"GET", "/teams/{id}/members/{user}"},
	{"PUT", "/teams/{id}/members/{user}"},
	{"DELETE", "/teams/{id}/members/{user}"},
	{"GET", "/teams/{id}/repos"},
	{"GET", "/teams/{id}/repos/{owner}/{repo}"},
	{"PUT", "/teams/{id}/repos/{owner}/{repo}"},
	{"DELETE", "/teams/{id}/repos/{owner}/{repo}"},
	{"GET", "/user/teams"},

	// Pull Requests
	{"GET", "/repos/{owner}/{repo}/pulls"},
	{"GET", "/repos/{owner}/{repo}/pulls/{number}"},
	{"POST", "/repos/{owner}/{repo}/pulls"},
	{"PATCH", "/repos/{owner}/{repo}/pulls/{number}"},
	{"GET", "/repos/{owner}/{repo}/pulls/{number}/commits"},
	{"GET", "/repos/{owner}/{repo}/pulls/{number}/files"},
	{"GET", "/repos/{owner}/{repo}/pulls/{number}/merge"},
	{"PUT", "/repos/{owner}/{repo}/pulls/{number}/merge"},
	{"GET", "/repos/{owner}/{repo}/pulls/{number}/comments"},
	{"GET", "/repos/{owner}/{repo}/pulls/comments"},
	{"POST", "/repos/{owner}/{repo}/pulls/{number}/comments"},
	{"PATCH", "/repos/{owner}/{repo}/pulls/comments/{id}"},
	{"DELETE", "/repos/{owner}/{repo}/pulls/comments/{id}"},

	// Repositories
	{"GET", "/user/repos"},
	{"GET", "/users/{user}/repos"},
	{"GET", "/orgs/{org}/repos"},
	{"GET", "/repositories"},
	{"POST", "/user/repos"},
	{"POST", "/orgs/{org}/repos"},
	{"GET", "/repos/{owner}/{repo}"},
	{"PATCH", "/repos/{owner}/{repo}"},
	{"GET", "/repos/{owner}/{repo}/contributors"},
	{"GET", "/repos/{owner}/{repo}/languages"},
	{"GET", "/repos/{owner}/{repo}/teams"},
	{"GET", "/repos/{owner}/{repo}/tags"},
	{"GET", "/repos/{owner}/{repo}/branches"},
	{"GET", "/repos/{owner}/{repo}/branches/{branch}"},
	{"DELETE", "/repos/{owner}/{repo}"},
	{"GET", "/repos/{owner}/{repo}/collaborators"},
	{"GET", "/repos/{owner}/{repo}/collaborators/{user}"},
	{"PUT", "/repos/{owner}/{repo}/collaborators/{user}"},
	{"DELETE", "/repos/{owner}/{repo}/collaborators/{user}"},
	{"GET", "/repos/{owner}/{repo}/comments"},
	{"GET", "/repos/{owner}/{repo}/commits/{sha}/comments"},
	{"POST", "/repos/{owner}/{repo}/commits/{sha}/comments"},
	{"GET", "/repos/{owner}/{repo}/comments/{id}"},
	{"PATCH", "/repos/{owner}/{repo}/comments/{id}"},
	{"DELETE", "/repos/{owner}/{repo}/comments/{id}"},
	{"GET", "/repos/{owner}/{repo}/commits"},
	{"GET", "/repos/{owner}/{repo}/commits/{sha}"},
	{"GET", "/repos/{owner}/{repo}/readme"},
	{"GET", "/repos/{owner}/{repo}/contents/{path...}"},
	{"PUT", "/repos/{owner}/{repo}/contents/{path...}"},
	{"DELETE", "/repos/{owner}/{repo}/contents/{path...}"},
	{"GET", "/repos/{owner}/{repo}/tarball/{ref}"},
	{"GET", "/repos/{owner}/{repo}/zipball/{ref}"},
	{"GET", "/repos/{owner}/{repo}/keys"},
	{"GET", "/repos/{owner}/{repo}/keys/{id}"},
	{"POST", "/repos/{owner}/{repo}/keys"},
	{"PATCH", "/repos/{owner}/{repo}/keys/{id}"},
	{"DELETE", "/repos/{owner}/{repo}/keys/{id}"},
	{"GET", "/repos/{owner}/{repo}/downloads"},
	{"GET", "/repos/{owner}/{repo}/downloads/{id}"},
	{"DELETE", "/repos/{owner}/{repo}/downloads/{id}"},
	{"GET", "/repos/{owner}/{repo}/forks"},
	{"POST", "/repos/{owner}/{repo}/forks"},
	{"GET", "/repos/{owner}/{repo}/hooks"},
	{"GET", "/repos/{owner}/{repo}/hooks/{id}"},
	{"POST", "/repos/{owner}/{repo}/hooks"},
	{"PATCH", "/repos/{owner}/{repo}/hooks/{id}"},
	{"POST", "/repos/{owner}/{repo}/hooks/{id}/tests"},
	{"DELETE", "/repos/{owner}/{repo}/hooks/{id}"},
	{"POST", "/repos/{owner}/{repo}/merges"},
	{"GET", "/repos/{owner}/{repo}/releases"},
	{"GET", "/repos/{owner}/{repo}/releases/{id}"},
	{"POST", "/repos/{owner}/{repo}/releases"},
	{"PATCH", "/repos/{owner}/{repo}/releases/{id}"},
	{"DELETE", "/repos/{owner}/{repo}/releases/{id}"},
	{"GET", "/repos/{owner}/{repo}/releases/{id}/assets"},
	{"GET", "/repos/{owner}/{repo}/stats/contributors"},
	{"GET", "/repos/{owner}/{repo}/stats/commit_activity"},
	{"GET", "/repos/{owner}/{repo}/stats/code_frequency"},
	{"GET", "/repos/{owner}/{repo}/stats/participation"},
	{"GET", "/repos/{owner}/{repo}/stats/punch_card"},
	{"GET", "/repos/{owner}/{repo}/statuses/{ref}"},
	{"POST", "/repos/{owner}/{repo}/statuses/{ref}"},

	// Search
	{"GET", "/search/repositories"},
	{"GET", "/search/issues"},
	{"GET", "/search/users"},
	{"GET", "/search/code"},

	// Users
	{"GET", "/users/{user}"},
	{"GET", "/user"},
	{"PATCH", "/user"},
	{"GET", "/users"},
	{"GET", "/user/emails"},
	{"POST", "/user/emails"},
	{"DELETE", "/user/emails"},
	{"GET", "/users/{user}/followers"},
	{"GET", "/user/followers"},
	{"GET", "/users/{user}/following"},
	{"GET", "/user/following"},
	{"GET", "/user/following/{user}"},
	{"GET", "/users/{user}/following/{target_user}"},
	{"PUT", "/user/following/{user}"},
	{"DELETE", "/user/following/{user}"},
	{"GET", "/users/{user}/keys"},
	{"GET", "/user/keys"},
	{"GET", "/user/keys/{id}"},
	{"POST", "/user/keys"},
	{"PATCH", "/user/keys/{id}"},
	{"DELETE", "/user/keys/{id}"},

	// Legacy Search
	{"GET", "/legacy/issues/search/{owner}/{repository}/{state}/{keyword}"},
	{"GET", "/legacy/repos/search/{keyword}"},
	{"GET", "/legacy/user/search/{keyword}"},
	{"GET", "/legacy/user/email/{email}"},
}

func extractPatternParams(path string) []string {
	var params []string
	for seg := range strings.SplitSeq(path, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			name := seg[1 : len(seg)-1]
			name = strings.TrimSuffix(name, "...")
			if name != "" && name != "$" {
				params = append(params, name)
			}
		}
	}
	return params
}

func materializeGitHubPath(pattern string) string {
	sampleValues := map[string]string{
		"owner":        "octocat",
		"repo":         "hello-world",
		"repository":   "hello-world",
		"org":          "github",
		"user":         "alice",
		"target_user":  "bob",
		"id":           "1024",
		"number":       "42",
		"sha":          "deadbeef01",
		"ref":          "v1.0.0",
		"ref...":       "heads/main",
		"branch":       "main",
		"name":         "bug",
		"assignee":     "carol",
		"client_id":    "cli-99",
		"access_token": "tok-xyz",
		"state":        "open",
		"keyword":      "router",
		"email":        "alice@example.com",
		"path...":      "docs/specs/router.md",
	}
	parts := strings.Split(pattern, "/")
	for i, seg := range parts {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			raw := seg[1 : len(seg)-1]
			if v, ok := sampleValues[raw]; ok {
				parts[i] = v
			} else {
				parts[i] = "val-" + strings.TrimSuffix(raw, "...")
			}
		}
	}
	return strings.Join(parts, "/")
}

func formatRouteSignature(idx int, params []string, lookup func(string) string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d", idx)
	for _, p := range params {
		fmt.Fprintf(&sb, "|%s=%s", p, lookup(p))
	}
	return sb.String()
}

// Verification 4: Real-World ~200-Route GitHub API Parity Test.
// Compares a flat native http.ServeMux oracle against both flat and nested
// Router.Group registrations on spine.Server across all ~200 routes, HEAD
// requests, 405 Allow headers, 404s, percent-encoded slashes, and path cleaning.
func TestVerification4_RealWorldGitHubAPIParity(t *testing.T) {
	if len(githubAPIRoutes) < 200 {
		t.Fatalf("expected >= 200 GitHub API routes, got %d", len(githubAPIRoutes))
	}

	oracle := http.NewServeMux()
	flatSrv := NewServer(StrictSlash(false))
	groupedSrv := NewServer(StrictSlash(false))

	// Pre-create realistic nested Router groups for groupedSrv.
	root := groupedSrv.Route("/")
	groupPrefixes := []string{
		"/repos/{owner}/{repo}/issues",
		"/repos/{owner}/{repo}/pulls",
		"/repos/{owner}/{repo}/git",
		"/repos/{owner}/{repo}/stats",
		"/repos/{owner}/{repo}",
		"/orgs/{org}",
		"/users/{user}",
		"/user",
		"/gists",
		"/teams/{id}",
		"/notifications",
		"/authorizations",
		"/applications/{client_id}",
		"/search",
		"/legacy",
	}
	groups := make(map[string]*Router, len(groupPrefixes))
	for _, gp := range groupPrefixes {
		groups[gp] = root.Group(gp)
	}

	for i, rt := range githubAPIRoutes {
		idx := i + 1
		params := extractPatternParams(rt.path)

		oracle.HandleFunc(rt.method+" "+rt.path, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(formatRouteSignature(idx, params, r.PathValue)))
		})

		spineHandler := func(c Context) error {
			return c.String(http.StatusOK, formatRouteSignature(idx, params, c.Request().PathValue))
		}
		flatSrv.Route("/").Handle(rt.method, rt.path, spineHandler)

		registered := false
		for _, gp := range groupPrefixes {
			if rt.path == gp {
				groups[gp].Handle(rt.method, "", spineHandler)
				registered = true
				break
			}
			if strings.HasPrefix(rt.path, gp+"/") {
				rel := strings.TrimPrefix(rt.path, gp)
				groups[gp].Handle(rt.method, rel, spineHandler)
				registered = true
				break
			}
		}
		if !registered {
			root.Handle(rt.method, rt.path, spineHandler)
		}
	}

	assertParity := func(t *testing.T, method, target string) int {
		t.Helper()
		run := func(h http.Handler) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(method, target, nil))
			return w
		}
		wOracle := run(oracle)
		for name, srv := range map[string]*Server{"flat": flatSrv, "grouped": groupedSrv} {
			wGot := run(srv)
			codeOracle, codeGot := wOracle.Code, wGot.Code
			if (codeOracle == http.StatusTemporaryRedirect || codeOracle == http.StatusPermanentRedirect) && codeGot == http.StatusMovedPermanently {
				codeOracle = codeGot
			}
			if codeOracle != codeGot {
				t.Fatalf("[%s] %s %s: status got=%d, oracle=%d", name, method, target, wGot.Code, wOracle.Code)
			}
			if wOracle.Header().Get("Location") != wGot.Header().Get("Location") {
				t.Fatalf("[%s] %s %s: Location got=%q, oracle=%q", name, method, target, wGot.Header().Get("Location"), wOracle.Header().Get("Location"))
			}
			if codeOracle == http.StatusMethodNotAllowed && wOracle.Header().Get("Allow") != wGot.Header().Get("Allow") {
				t.Fatalf("[%s] %s %s: Allow got=%q, oracle=%q", name, method, target, wGot.Header().Get("Allow"), wOracle.Header().Get("Allow"))
			}
			if codeOracle == http.StatusOK && method != http.MethodHead && wOracle.Body.String() != wGot.Body.String() {
				t.Fatalf("[%s] %s %s: body got=%q, oracle=%q", name, method, target, wGot.Body.String(), wOracle.Body.String())
			}
		}
		return wOracle.Code
	}

	// 1. Replay every registered route (+ HEAD for GET routes) and ensure 200 OK.
	for _, rt := range githubAPIRoutes {
		target := materializeGitHubPath(rt.path)
		if code := assertParity(t, rt.method, target); code != http.StatusOK {
			t.Fatalf("positive hit %s %s (from %s): status=%d, want 200", rt.method, target, rt.path, code)
		}
		if rt.method == http.MethodGet {
			if code := assertParity(t, http.MethodHead, target); code != http.StatusOK {
				t.Fatalf("HEAD hit %s (from %s): status=%d, want 200", target, rt.path, code)
			}
		}
	}

	// 2. Replay 405 Method Not Allowed across representative single- and multi-method endpoints.
	probe405 := []struct {
		method string
		path   string
	}{
		{"POST", "/meta"},
		{"DELETE", "/emojis"},
		{"PUT", "/gists/1024"},
		{"POST", "/gists/1024"},
		{"OPTIONS", "/gists/1024"},
		{"PUT", "/repos/octocat/hello-world"},
		{"POST", "/repos/octocat/hello-world/issues/42"},
		{"DELETE", "/repos/octocat/hello-world/issues/42"},
		{"PUT", "/repos/octocat/hello-world/pulls/42"},
		{"POST", "/repos/octocat/hello-world/git/refs/heads/main"},
		{"POST", "/repos/octocat/hello-world/contents/docs/readme.md"},
		{"DELETE", "/orgs/github"},
		{"PUT", "/users/alice"},
		{"POST", "/search/repositories"},
	}
	for _, tc := range probe405 {
		assertParity(t, tc.method, tc.path)
	}

	// 3. Replay 404, trailing-slash, percent-encoded %2F, and path-cleaning edge cases.
	edgeCases := []struct {
		method string
		path   string
	}{
		{"GET", "/"},
		{"GET", "/v2/unknown"},
		{"GET", "/repos/octocat"},
		{"GET", "/repos/octocat/hello-world/nonexistent"},
		{"GET", "/users/alice/"},
		{"GET", "/repos/octocat/hello-world/issues/"},
		{"GET", "/repos/octocat/hello%2Fworld/issues/42"},
		{"GET", "//users/alice"},
		{"GET", "/repos/octocat/./hello-world/issues/42"},
		{"GET", "/repos/octocat/tmp/../hello-world/issues/42"},
		{"POST", "/repos/octocat/tmp/../hello-world/issues"},
	}
	for _, tc := range edgeCases {
		assertParity(t, tc.method, tc.path)
	}
}

// Tests the four classic GitHub v3 API route pairs that conflict under Go 1.22+
// http.ServeMux specificity rules:
//   - Both native ServeMux and spine.Server reject the unconstrained pair (F1 parity).
//   - Constraining {number:[0-9]+} in spine.Server disambiguates both routes cleanly.
func TestVerification4_GitHubAPIAmbiguousPairs(t *testing.T) {
	pairs := []struct {
		name     string
		method   string
		a, b     string
		aRegex   string
		sampleA  string
		sampleB  string
		wantNumA string
		wantIDB  string
	}{
		{
			name:     "issue-comments",
			method:   http.MethodGet,
			a:        "/repos/{owner}/{repo}/issues/{number}/comments",
			b:        "/repos/{owner}/{repo}/issues/comments/{id}",
			aRegex:   "/repos/{owner}/{repo}/issues/{number:[0-9]+}/comments",
			sampleA:  "/repos/octocat/hello-world/issues/42/comments",
			sampleB:  "/repos/octocat/hello-world/issues/comments/99",
			wantNumA: "42",
			wantIDB:  "99",
		},
		{
			name:     "issue-events",
			method:   http.MethodGet,
			a:        "/repos/{owner}/{repo}/issues/{number}/events",
			b:        "/repos/{owner}/{repo}/issues/events/{id}",
			aRegex:   "/repos/{owner}/{repo}/issues/{number:[0-9]+}/events",
			sampleA:  "/repos/octocat/hello-world/issues/7/events",
			sampleB:  "/repos/octocat/hello-world/issues/events/88",
			wantNumA: "7",
			wantIDB:  "88",
		},
		{
			name:     "pull-comments",
			method:   http.MethodGet,
			a:        "/repos/{owner}/{repo}/pulls/{number}/comments",
			b:        "/repos/{owner}/{repo}/pulls/comments/{id}",
			aRegex:   "/repos/{owner}/{repo}/pulls/{number:[0-9]+}/comments",
			sampleA:  "/repos/octocat/hello-world/pulls/15/comments",
			sampleB:  "/repos/octocat/hello-world/pulls/comments/303",
			wantNumA: "15",
			wantIDB:  "303",
		},
		{
			name:     "delete-issue-labels-vs-comments",
			method:   http.MethodDelete,
			a:        "/repos/{owner}/{repo}/issues/{number}/labels",
			b:        "/repos/{owner}/{repo}/issues/comments/{id}",
			aRegex:   "/repos/{owner}/{repo}/issues/{number:[0-9]+}/labels",
			sampleA:  "/repos/octocat/hello-world/issues/21/labels",
			sampleB:  "/repos/octocat/hello-world/issues/comments/505",
			wantNumA: "21",
			wantIDB:  "505",
		},
	}

	for _, tc := range pairs {
		t.Run(tc.name, func(t *testing.T) {
			// Native ServeMux must reject the unconstrained pair.
			var nativePanicked bool
			func() {
				defer func() {
					if recover() != nil {
						nativePanicked = true
					}
				}()
				mux := http.NewServeMux()
				mux.HandleFunc(tc.method+" "+tc.a, benchmarkRawEmptyHandler)
				mux.HandleFunc(tc.method+" "+tc.b, benchmarkRawEmptyHandler)
			}()
			if !nativePanicked {
				t.Fatalf("expected native ServeMux to reject ambiguous pair %q vs %q", tc.a, tc.b)
			}

			// spine.Server must also reject the unconstrained pair with F1 conflict diagnostics.
			var spineErr string
			func() {
				defer func() {
					if r := recover(); r != nil {
						spineErr = fmt.Sprint(r)
					}
				}()
				srv := NewServer()
				srv.Route("/").Handle(tc.method, tc.a, benchmarkEmptyHandler)
				srv.Route("/").Handle(tc.method, tc.b, benchmarkEmptyHandler)
			}()
			if spineErr == "" || !strings.Contains(spineErr, "route conflict") {
				t.Fatalf("expected spine F1 route conflict panic, got %q", spineErr)
			}

			// Constraining {number:[0-9]+} disambiguates both endpoints cleanly.
			srv := NewServer()
			r := srv.Route("/")
			r.Handle(tc.method, tc.aRegex, func(c Context) error {
				return c.String(200, "A:"+c.Vars().Get("owner")+"/"+c.Vars().Get("repo")+"#"+c.Vars().Get("number"))
			})
			r.Handle(tc.method, tc.b, func(c Context) error {
				return c.String(200, "B:"+c.Vars().Get("owner")+"/"+c.Vars().Get("repo")+"@"+c.Vars().Get("id"))
			})

			wA := httptest.NewRecorder()
			srv.ServeHTTP(wA, httptest.NewRequest(tc.method, tc.sampleA, nil))
			if wA.Code != 200 || wA.Body.String() != "A:octocat/hello-world#"+tc.wantNumA {
				t.Fatalf("sampleA %s: got %d %q", tc.sampleA, wA.Code, wA.Body.String())
			}

			wB := httptest.NewRecorder()
			srv.ServeHTTP(wB, httptest.NewRequest(tc.method, tc.sampleB, nil))
			if wB.Code != 200 || wB.Body.String() != "B:octocat/hello-world@"+tc.wantIDB {
				t.Fatalf("sampleB %s: got %d %q", tc.sampleB, wB.Code, wB.Body.String())
			}
		})
	}
}

// Verifies StrictSlash(true) behavior on the full ~200-route GitHub API table.
func TestVerification4_GitHubAPIStrictSlash(t *testing.T) {
	srv := NewServer(StrictSlash(true))
	r := srv.Route("/")
	for _, rt := range githubAPIRoutes {
		r.Handle(rt.method, rt.path, benchmarkEmptyHandler)
	}

	// Trailing-slash variant of an existing route redirects 301 preserving query string.
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/repos/octocat/hello-world/issues/?page=2&per_page=50", nil))
	if w.Code != http.StatusMovedPermanently {
		t.Fatalf("expected 301, got %d", w.Code)
	}
	if got := w.Header().Get("Location"); got != "/repos/octocat/hello-world/issues?page=2&per_page=50" {
		t.Fatalf("Location = %q, want %q", got, "/repos/octocat/hello-world/issues?page=2&per_page=50")
	}

	// Non-existent trailing-slash path still returns 404.
	w404 := httptest.NewRecorder()
	srv.ServeHTTP(w404, httptest.NewRequest(http.MethodGet, "/repos/octocat/hello-world/missing/", nil))
	if w404.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w404.Code)
	}
}

// Real-world GitHub API (~200 routes) benchmark directly comparing native ServeMux
// against spine.Server with identical empty handlers.
func BenchmarkRealWorldGitHubAPI_VsNativeServeMux(b *testing.B) {
	native := http.NewServeMux()
	srv := NewServer(StrictSlash(false))
	r := srv.Route("/")

	for _, rt := range githubAPIRoutes {
		native.HandleFunc(rt.method+" "+rt.path, benchmarkRawEmptyHandler)
		r.Handle(rt.method, rt.path, benchmarkEmptyHandler)
	}

	b.Run("native-ServeMux/static-hit", func(b *testing.B) {
		runBench(b, native, http.MethodGet, "/meta", 204)
	})
	b.Run("spine-Server/static-hit", func(b *testing.B) {
		runBench(b, srv, http.MethodGet, "/meta", 204)
	})
	b.Run("native-ServeMux/deep-param-hit", func(b *testing.B) {
		runBench(b, native, http.MethodGet, "/repos/octocat/hello-world/issues/42/labels", 204)
	})
	b.Run("spine-Server/deep-param-hit", func(b *testing.B) {
		runBench(b, srv, http.MethodGet, "/repos/octocat/hello-world/issues/42/labels", 204)
	})
	b.Run("native-ServeMux/405", func(b *testing.B) {
		runBench(b, native, http.MethodPut, "/gists/1024", 405)
	})
	b.Run("spine-Server/405", func(b *testing.B) {
		runBench(b, srv, http.MethodPut, "/gists/1024", 405)
	})
	b.Run("native-ServeMux/404", func(b *testing.B) {
		runBench(b, native, http.MethodGet, "/repos/octocat/hello-world/unknown", 404)
	})
	b.Run("spine-Server/404", func(b *testing.B) {
		runBench(b, srv, http.MethodGet, "/repos/octocat/hello-world/unknown", 404)
	})
}
