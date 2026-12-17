package http

import (
	"fmt"
	"net/http"
)

// WalkRouteFunc is the type of the function called for each route visited by Walk.
type WalkRouteFunc func(RouteInfo) error

// RouteInfo is an HTTP route info.
type RouteInfo struct {
	Path   string
	Method string
}

// HandlerFunc defines a function to serve HTTP requests.
type HandlerFunc func(Context) error

// Router is an HTTP router.
type Router struct {
	prefix  string
	srv     *Server
	filters []FilterFunc
}

func newRouter(prefix string, srv *Server, filters ...FilterFunc) *Router {
	r := &Router{
		prefix:  prefix,
		srv:     srv,
		filters: filters,
	}
	return r
}

// Group returns a new router group.
func (r *Router) Group(prefix string, filters ...FilterFunc) *Router {
	newFilters := make([]FilterFunc, 0, len(r.filters)+len(filters))
	newFilters = append(newFilters, r.filters...)
	newFilters = append(newFilters, filters...)
	return newRouter(joinPath(r.prefix, prefix), r.srv, newFilters...)
}

// Handle registers a ServeMux or legacy path template. Overlapping paths
// are tried in registration order. A rejected regex falls through to the
// next candidate before filters run. Explicit HEAD and custom verbs retain
// their own dispatch. A method of "*" matches all methods; "" panics.
func (r *Router) Handle(method, relativePath string, h HandlerFunc, filters ...FilterFunc) {
	if method == "" {
		panic(fmt.Sprintf("invalid method %q for route %q: use \"*\" to match all methods", method, relativePath))
	}
	next := r.handlerOf(h)
	next = FilterChain(filters...)(next)
	next = FilterChain(r.filters...)(next)
	if method == "*" {
		method = ""
	}
	r.srv.register(method, r.srv.fullPath(joinPath(r.prefix, relativePath)), next)
}

// HandleAction registers a custom-verb handler (e.g. ":publish") under a
// compiled ServeMux pattern. Multiple actions — even across different services —
// sharing the same method and pattern dispatch in O(1) by suffix, with the
// action stripped from the last wildcard via Request.SetPathValue before
// filters and h execute.
func (r *Router) HandleAction(method, pattern, action, template string, h HandlerFunc, filters ...FilterFunc) {
	r.HandlePrepared(method, pattern, action, template, nil, h, filters...)
}

// HandlePrepared registers a compiled pattern. After wildcard remapping and
// action selection, prepare may enrich the request or reject it with a 404.
// Route and group filters see only the prepared, accepted request.
func (r *Router) HandlePrepared(method, pattern, action, tpl string, prepare func(*http.Request) (*http.Request, bool), h HandlerFunc, filters ...FilterFunc) {
	if method == "" {
		panic(fmt.Sprintf("invalid method %q for route %q: use \"*\" to match all methods", method, pattern))
	}
	next := r.handlerOf(h)
	next = FilterChain(filters...)(next)
	next = FilterChain(r.filters...)(next)
	if method == "*" {
		method = ""
	}
	prefix := r.srv.fullPath(r.prefix)
	// Regex scopes are checked before native dispatch. Keep generated
	// patterns relative so escaped RPC segments keep ServeMux semantics.
	mount := prefix
	if r.srv.regexScope != nil {
		mount = r.prefix
	}
	fullPattern := joinPath(escapeRouteLiteral(mount), pattern)
	fullTemplate := joinPath(prefix, pattern)
	if tpl != "" {
		fullTemplate = joinPath(prefix, tpl)
	}
	r.srv.registerAction(method, fullPattern, action, routeEntry{template: fullTemplate, handler: next, prepare: prepare})
}

// handlerOf wraps a spine handler with the request context and error encoder.
func (r *Router) handlerOf(h HandlerFunc) http.Handler {
	return http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		ctx := &wrapper{router: r}
		ctx.Reset(res, req)
		if err := h(ctx); err != nil {
			r.srv.ene(res, req, err)
		}
	})
}

// GET registers a new GET route for a path with matching handler in the router.
func (r *Router) GET(path string, h HandlerFunc, m ...FilterFunc) {
	r.Handle(http.MethodGet, path, h, m...)
}

// HEAD registers a new HEAD route for a path with matching handler in the router.
func (r *Router) HEAD(path string, h HandlerFunc, m ...FilterFunc) {
	r.Handle(http.MethodHead, path, h, m...)
}

// POST registers a new POST route for a path with matching handler in the router.
func (r *Router) POST(path string, h HandlerFunc, m ...FilterFunc) {
	r.Handle(http.MethodPost, path, h, m...)
}

// PUT registers a new PUT route for a path with matching handler in the router.
func (r *Router) PUT(path string, h HandlerFunc, m ...FilterFunc) {
	r.Handle(http.MethodPut, path, h, m...)
}

// PATCH registers a new PATCH route for a path with matching handler in the router.
func (r *Router) PATCH(path string, h HandlerFunc, m ...FilterFunc) {
	r.Handle(http.MethodPatch, path, h, m...)
}

// DELETE registers a new DELETE route for a path with matching handler in the router.
func (r *Router) DELETE(path string, h HandlerFunc, m ...FilterFunc) {
	r.Handle(http.MethodDelete, path, h, m...)
}

// CONNECT registers a new CONNECT route for a path with matching handler in the router.
func (r *Router) CONNECT(path string, h HandlerFunc, m ...FilterFunc) {
	r.Handle(http.MethodConnect, path, h, m...)
}

// OPTIONS registers a new OPTIONS route for a path with matching handler in the router.
func (r *Router) OPTIONS(path string, h HandlerFunc, m ...FilterFunc) {
	r.Handle(http.MethodOptions, path, h, m...)
}

// TRACE registers a new TRACE route for a path with matching handler in the router.
func (r *Router) TRACE(path string, h HandlerFunc, m ...FilterFunc) {
	r.Handle(http.MethodTrace, path, h, m...)
}
