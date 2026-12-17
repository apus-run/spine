package http

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
)

type routeVarsCtxKey struct{}

// WithVars attaches pre-composed path variables to ctx so Context.Vars and
// DefaultRequestVars return them directly.
func WithVars(ctx context.Context, vars url.Values) context.Context {
	return context.WithValue(ctx, routeVarsCtxKey{}, vars)
}

// unmatchedOperation is the fixed initial Operation and path template of the
// request-scoped Transport for requests that no route has been selected for
// yet (including 404/405 and framework redirects).
const unmatchedOperation = "http.unmatched"

// headerOperation is the fixed Operation and path template used when a
// HandleHeader dispatch handles a request.
const headerOperation = "http.header"

// headerRoute records one HandleHeader registration: dispatch runs before
// normal routing in registration order; the first match handles the request.
type headerRoute struct {
	key     string
	val     string
	handler http.Handler
}

// Gorilla compares literals against the decoded URL.Path. Protect percent
// signs when handing a manual route or mount prefix to ServeMux. Generated
// ServeMux patterns already have their own escaping.
func escapeRouteLiteral(p string) string {
	return strings.ReplaceAll(p, "%", "%25")
}

// exactPattern maps trailing-slash exact registrations (including "/") to the
// ServeMux "{$}" terminator so they match only that exact path, while subtree
// matching remains the responsibility of HandlePrefix.
func exactPattern(p string) string {
	if p == "/" || strings.HasSuffix(p, "/") {
		return p + "{$}"
	}
	return p
}

// patternWildcards returns the wildcard names of a ServeMux pattern in order,
// ignoring the "{$}" exactness terminator and stripping "..." suffixes.
func patternWildcards(pattern string) []string {
	var names []string
	for i := 0; i < len(pattern); {
		if pattern[i] != '{' {
			i++
			continue
		}
		j := varEnd(pattern[i:])
		if j < 0 {
			break
		}
		name, _, _ := cutVar(pattern[i+1 : i+j])
		name = strings.TrimSuffix(name, "...")
		if name != "$" && name != "" {
			names = append(names, name)
		}
		i += j + 1
	}
	return names
}

// requestVars materializes one mutable map per matched request. Generated
// field assignments may use raw wildcards only until this map is exposed.
type requestVars struct {
	bindings pathBindings // nil for native routes; empty for compiled routes without RPC variables
	renamed  bool
	cached   atomic.Pointer[url.Values]
}

func (v *requestVars) values(r *http.Request) url.Values {
	if cached := v.cached.Load(); cached != nil {
		return *cached
	}
	var values url.Values
	if v.bindings != nil {
		values = v.bindings.values(r)
	} else {
		values = nativePathVars(r)
	}
	if v.cached.CompareAndSwap(nil, &values) {
		return values
	}
	return *v.cached.Load()
}

// extractPathVars returns pre-composed vars if attached via WithVars, or lazily
// reads the matched ServeMux pattern's wildcard values from r.PathValue.
func extractPathVars(r *http.Request) url.Values {
	if r == nil {
		return url.Values{}
	}
	switch vars := r.Context().Value(routeVarsCtxKey{}).(type) {
	case *requestVars:
		return vars.values(r)
	case url.Values:
		return vars
	}
	return nativePathVars(r)
}

func nativePathVars(r *http.Request) url.Values {
	if r.Pattern == "" {
		return url.Values{}
	}
	names := patternWildcards(r.Pattern)
	if len(names) == 0 {
		return url.Values{}
	}
	vars := make(url.Values, len(names))
	for _, name := range names {
		vars[name] = []string{r.PathValue(name)}
	}
	return vars
}

// joinPath combines a route prefix and a relative path while preserving a
// trailing slash on rel so subtree/exact-slash registrations survive composition.
func joinPath(prefix, rel string) string {
	// A slash inside a constraint can be followed by a regex dot or an
	// empty alternative. Hide only those slashes while cleaning literal paths.
	var p string
	if strings.Contains(prefix, "{") || strings.Contains(rel, "{") {
		mask := "\x00"
		for strings.Contains(prefix, mask) || strings.Contains(rel, mask) {
			mask += "\x00"
		}
		p = path.Join(maskConstraintSlashes(prefix, mask), maskConstraintSlashes(rel, mask))
		p = strings.ReplaceAll(p, mask, "/")
	} else {
		p = path.Join(prefix, rel)
	}
	if p == "/" {
		return "/"
	}
	if strings.HasSuffix(rel, "/") && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

func maskConstraintSlashes(tpl, mask string) string {
	var b strings.Builder
	for {
		start := strings.IndexByte(tpl, '{')
		if start < 0 {
			break
		}
		end := varEnd(tpl[start:])
		if end < 0 {
			break
		}
		b.WriteString(tpl[:start])
		b.WriteString(strings.ReplaceAll(tpl[start:start+end+1], "/", mask))
		tpl = tpl[start+end+1:]
	}
	b.WriteString(tpl)
	return b.String()
}
