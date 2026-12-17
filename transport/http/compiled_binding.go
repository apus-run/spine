package http

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// PathBinding describes how literal segments and matched wildcards form a field value.
type PathBinding struct {
	Field     string
	Segments  []string
	Wildcards []string
}

// RouteBinding describes a logical HTTP route registered by generated services.
type RouteBinding struct {
	Template string
	Action   string
	Bindings []PathBinding
	Handler  HandlerFunc
}

type pathBindings []PathBinding

func (bindings pathBindings) values(r *http.Request) url.Values {
	vars := make(url.Values, len(bindings))
	for _, b := range bindings {
		vars.Set(b.Field, b.Value(r))
	}
	return vars
}

// Value composes the business field value from the matched request.
func (b PathBinding) Value(r *http.Request) string {
	var value strings.Builder
	wi := 0
	for i, seg := range b.Segments {
		if i != 0 {
			value.WriteByte('/')
		}
		if seg == "*" || seg == "**" {
			value.WriteString(r.PathValue(b.Wildcards[wi]))
			wi++
		} else {
			value.WriteString(seg)
		}
	}
	return value.String()
}

// HandleBindings registers compiled routes, retaining the original templates
// and business field names for filters, decoders and streaming handlers.
func (r *Router) HandleBindings(method, pattern string, bindings ...RouteBinding) {
	pattern, renamed := scopeBindingPattern(r.srv.fullPath(r.prefix), pattern)
	for _, b := range bindings {
		// A compiled route with no RPC variables still has an explicit empty binding set.
		owned := make(pathBindings, len(b.Bindings))
		copy(owned, b.Bindings)
		for i := range owned {
			owned[i].Segments = slices.Clone(owned[i].Segments)
			owned[i].Wildcards = slices.Clone(owned[i].Wildcards)
			for j, name := range owned[i].Wildcards {
				if alias, ok := renamed[name]; ok {
					owned[i].Wildcards[j] = alias
				}
			}
		}
		prepare := func(req *http.Request) (*http.Request, bool) {
			state := &requestVars{bindings: owned, renamed: len(renamed) != 0}
			return req.WithContext(context.WithValue(req.Context(), routeVarsCtxKey{}, state)), true
		}
		r.HandlePrepared(method, pattern, b.Action, b.Template, prepare, b.Handler)
	}
}

// scopeBindingPattern keeps prefix names available on Request.PathValue.
// Only RPC wildcards that collide with the prefix get a private name.
func scopeBindingPattern(prefix, pattern string) (string, map[string]string) {
	prefixNames := patternWildcards(prefix)
	if len(prefixNames) == 0 {
		return pattern, nil
	}
	reserved := make(map[string]bool)
	for _, n := range prefixNames {
		reserved[n] = true
	}
	for _, n := range patternWildcards(pattern) {
		reserved[n] = true
	}
	var renamed map[string]string
	parts := strings.Split(pattern, "/")
	for i, part := range parts {
		if !strings.HasPrefix(part, "{") || !strings.HasSuffix(part, "}") {
			continue
		}
		inner := part[1 : len(part)-1]
		name := strings.TrimSuffix(inner, "...")
		if !slices.Contains(prefixNames, name) {
			continue
		}
		alias := name
		for n := 1; reserved[alias]; n++ {
			alias = name + "_" + strconv.Itoa(n)
		}
		reserved[alias] = true
		if renamed == nil {
			renamed = make(map[string]string)
		}
		renamed[name] = alias
		parts[i] = "{" + alias + inner[len(name):] + "}"
	}
	if renamed == nil {
		return pattern, nil
	}
	return strings.Join(parts, "/"), renamed
}

// A manual child can reuse a mount name. Keep Request.PathValue scoped
// to the parent while Vars and BindVars expose the child's field.
func childVars(aliases map[string]string) func(*http.Request) (*http.Request, bool) {
	return func(r *http.Request) (*http.Request, bool) {
		vars := nativePathVars(r)
		for field, alias := range aliases {
			vars.Set(field, r.PathValue(alias))
		}
		return r.WithContext(WithVars(r.Context(), vars)), true
	}
}
