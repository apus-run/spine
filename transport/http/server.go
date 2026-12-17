package http

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/apus-run/spine/v3/internal/endpoint"
	"github.com/apus-run/spine/v3/internal/host"
	"github.com/apus-run/spine/v3/internal/matcher"
	"github.com/apus-run/spine/v3/log"
	"github.com/apus-run/spine/v3/middleware"
	"github.com/apus-run/spine/v3/transport"
)

var (
	_ transport.Server     = (*Server)(nil)
	_ transport.Endpointer = (*Server)(nil)
	_ http.Handler         = (*Server)(nil)
)

// ServerOption is an HTTP server option.
type ServerOption func(*Server)

func Network(network string) ServerOption        { return func(s *Server) { s.network = network } }
func Address(addr string) ServerOption           { return func(s *Server) { s.address = addr } }
func Endpoint(endpoint *url.URL) ServerOption    { return func(s *Server) { s.endpoint = endpoint } }
func Timeout(timeout time.Duration) ServerOption { return func(s *Server) { s.timeout = timeout } }
func Middleware(m ...middleware.Middleware) ServerOption {
	return func(o *Server) { o.middleware.Use(m...) }
}
func Filter(filters ...FilterFunc) ServerOption { return func(o *Server) { o.filters = filters } }
func RequestVarsDecoder(dec DecodeRequestFunc) ServerOption {
	return func(o *Server) { o.decVars = dec }
}

func RequestQueryDecoder(dec DecodeRequestFunc) ServerOption {
	return func(o *Server) { o.decQuery = dec }
}

func RequestDecoder(dec DecodeRequestFunc) ServerOption  { return func(o *Server) { o.decBody = dec } }
func ResponseEncoder(en EncodeResponseFunc) ServerOption { return func(o *Server) { o.enc = en } }
func ErrorEncoder(en EncodeErrorFunc) ServerOption       { return func(o *Server) { o.ene = en } }
func TLSConfig(c *tls.Config) ServerOption               { return func(o *Server) { o.tlsConf = c } }

func StrictSlash(strictSlash bool) ServerOption {
	return func(o *Server) { o.strictSlash = strictSlash }
}
func Listener(lis net.Listener) ServerOption      { return func(s *Server) { s.lis = lis } }
func NotFoundHandler(h http.Handler) ServerOption { return func(s *Server) { s.notFound = h } }
func MethodNotAllowedHandler(h http.Handler) ServerOption {
	return func(s *Server) { s.methodNotAllowed = h }
}

// WithGRPC mounts a gRPC handler (such as *grpc.Server) on the same port as
// this HTTP server, enabling single-port HTTP/1.1 + h2c + gRPC dispatch.
func WithGRPC(h http.Handler) ServerOption {
	return func(s *Server) { s.grpcHandler = h }
}

func PathPrefix(prefix string) ServerOption {
	return func(s *Server) {
		if prefix != "" && !strings.HasPrefix(prefix, "/") {
			prefix = "/" + prefix
		}
		s.prefix = joinPath(s.prefix, prefix)
	}
}

// Server is an HTTP server wrapper backed directly by net/http.ServeMux.
// Register routes before calling Start or serving the first request.
type Server struct {
	*http.Server
	lis      net.Listener
	tlsConf  *tls.Config
	endpoint *url.URL
	err      error
	network  string
	address  string
	timeout  time.Duration
	filters  []FilterFunc

	middleware matcher.Matcher
	decVars    DecodeRequestFunc
	decQuery   DecodeRequestFunc
	decBody    DecodeRequestFunc
	enc        EncodeResponseFunc
	ene        EncodeErrorFunc

	strictSlash      bool
	prefix           string
	native           nativeIndex
	regexRoutes      regexIndex
	scope            *http.ServeMux
	regexScope       *regexRoute
	scopedTails      *nativeIndex
	frozen           atomic.Bool
	headerRoutes     []headerRoute
	routes           []RouteInfo
	notFound         http.Handler
	methodNotAllowed http.Handler
	grpcHandler      http.Handler
}

// NewServer creates an HTTP server by options.
func NewServer(opts ...ServerOption) *Server {
	srv := &Server{
		network:     "tcp",
		address:     ":0",
		timeout:     1 * time.Second,
		middleware:  matcher.New(),
		strictSlash: true,
		decQuery:    DefaultRequestQuery,
		decBody:     DefaultRequestDecoder,
		enc:         DefaultResponseEncoder,
		ene:         DefaultErrorEncoder,
	}
	for _, o := range opts {
		o(srv)
	}
	if prefix := strings.TrimSuffix(srv.prefix, "/"); needsPathRegexp(prefix) {
		srv.regexScope = compileRegexPrefix(prefix, nil)
	} else if prefix != "" {
		prefix = escapeRouteLiteral(prefix)
		srv.scope = http.NewServeMux()
		srv.scope.HandleFunc(prefix, srv.dispatch)
		srv.scope.HandleFunc(prefix+"/", srv.dispatch)
	}
	handler := http.Handler(http.HandlerFunc(srv.route))
	if len(srv.filters) > 0 {
		handler = FilterChain(srv.filters...)(handler)
	}
	rootHandler := srv.transportHandler(handler)
	srv.Server = &http.Server{
		TLSConfig: srv.tlsConf,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !srv.frozen.Load() {
				srv.frozen.Store(true)
			}
			rootHandler.ServeHTTP(w, r)
		}),
	}
	if srv.grpcHandler != nil {
		var protocols http.Protocols
		protocols.SetHTTP1(true)
		protocols.SetHTTP2(true)
		protocols.SetUnencryptedHTTP2(true)
		srv.Protocols = &protocols
	}
	return srv
}

func (s *Server) isNativeGRPC(r *http.Request) bool {
	return s.grpcHandler != nil && r.ProtoMajor == 2 && isGRPCContentType(r.Header.Get("Content-Type"))
}

// Match the native gRPC media type and its codec suffix or parameters.
func isGRPCContentType(value string) bool {
	const base = "application/grpc"
	suffix, ok := strings.CutPrefix(value, base)
	return ok && (suffix == "" || suffix[0] == '+' || suffix[0] == ';')
}

func (s *Server) Use(selector string, m ...middleware.Middleware) { s.middleware.Add(selector, m...) }

func (s *Server) WalkRoute(fn WalkRouteFunc) error {
	for _, r := range s.routes {
		if r.Method == "" {
			continue
		}
		if err := fn(r); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) WalkHandle(handle func(method, path string, handler http.HandlerFunc)) error {
	return s.WalkRoute(func(r RouteInfo) error {
		handle(r.Method, r.Path, s.ServeHTTP)
		return nil
	})
}

func (s *Server) Route(prefix string, filters ...FilterFunc) *Router {
	return newRouter(prefix, s, filters...)
}

func (s *Server) Handle(path string, h http.Handler)         { s.register("", s.fullPath(path), h) }
func (s *Server) HandleFunc(path string, h http.HandlerFunc) { s.register("", s.fullPath(path), h) }

func (s *Server) HandlePrefix(prefix string, h http.Handler) {
	full := s.fullPath(prefix)
	if needsPathRegexp(full) {
		s.assertNotFrozen()
		route := compileRegexPrefix(full, h)
		route.order = len(s.routes)
		s.routes = append(s.routes, RouteInfo{Path: full})
		s.regexRoutes.add(route)
		return
	}
	if full == "/" || strings.HasSuffix(full, "/") {
		s.registerPattern(full, h)
		return
	}
	s.registerPattern(full, h)
	s.registerPattern(full+"/", h)
}

func (s *Server) HandleHeader(key, val string, h http.HandlerFunc) {
	s.assertNotFrozen()
	s.headerRoutes = append(s.headerRoutes, headerRoute{key: key, val: val, handler: h})
}

func (s *Server) ServeHTTP(res http.ResponseWriter, req *http.Request) {
	s.Handler.ServeHTTP(res, req)
}

func (s *Server) assertNotFrozen() {
	if s.frozen.Load() {
		panic("http: cannot register routes after server has started")
	}
}

func (s *Server) fullPath(p string) string {
	if s.prefix == "" || s.prefix == "/" {
		return p
	}
	return joinPath(s.prefix, p)
}

func validateMethod(method, pattern string) {
	for i := 0; i < len(method); i++ {
		if c := method[i]; c == ' ' || c == '\t' || c == '/' {
			panic(fmt.Sprintf("invalid method %q for route %q", method, pattern))
		}
	}
}

func (s *Server) register(method, p string, h http.Handler) {
	s.assertNotFrozen()
	if p == "" {
		panic("invalid route path \"\": empty")
	}
	entry := routeEntry{template: p, handler: h}
	// A regex on the mount must not turn an ordinary child into a
	// competing regex route. Keep it in the same slot as compiled actions.
	if scope := s.regexScope; scope != nil {
		if rel, ok := strings.CutPrefix(p, scope.template); ok && strings.HasPrefix(rel, "/") && !needsPathRegexp(rel) {
			p = rel
		}
	}
	if needsPathRegexp(p) {
		validateMethod(method, p)
		route, err := compilePathRegexp(method, p, entry, s.strictSlash, false)
		if err != nil {
			panic(err)
		}
		route.order = len(s.routes)
		s.routes = append(s.routes, RouteInfo{Method: method, Path: p})
		s.regexRoutes.add(route)
		return
	}
	pattern, action := p, ""
	if needsLegacyRoute(p) {
		cr, err := CompileLegacyRoute(p)
		if err != nil {
			panic(err)
		}
		pattern, action, entry.prepare = cr.Pattern, cr.Action, legacyPrepare(cr)
	}
	pattern = escapeRouteLiteral(pattern)
	s.registerAction(method, exactPattern(pattern), action, entry)
}

func (s *Server) registerPattern(pattern string, h http.Handler) {
	s.assertNotFrozen()
	s.attachSlot("", escapeRouteLiteral(pattern), "", routeEntry{template: pattern, handler: h})
	s.routes = append(s.routes, RouteInfo{Path: pattern})
}

func (s *Server) registerAction(method, patternPath, action string, entry routeEntry) {
	s.assertNotFrozen()
	validateMethod(method, patternPath)
	pattern := patternPath
	if method != "" {
		pattern = method + " " + patternPath
	}
	s.attachSlot(method, pattern, action, entry)
	s.routes = append(s.routes, RouteInfo{Method: method, Path: entry.template})
}

func (s *Server) attachSlot(method, pattern, action string, entry routeEntry) {
	entry.order = len(s.routes)
	// Reserve the mount names even when a manual registration creates
	// the shared slot before generated bindings have been attached.
	internal := pattern
	if scope := s.regexScope; scope != nil {
		var aliases map[string]string
		internal, aliases = scopeBindingPattern(scope.template, pattern)
		if len(aliases) != 0 && entry.prepare == nil {
			entry.prepare = childVars(aliases)
		}
	}
	index := &s.native
	// When both sides can consume slashes only the joined expression
	// determines the split. Keep these slots out of the fixed-depth tree.
	if s.regexScope != nil && s.regexScope.boundary != nil && (strings.HasSuffix(internal, "...}") || strings.HasSuffix(internal, "/")) {
		if s.scopedTails == nil {
			s.scopedTails = new(nativeIndex)
		}
		index = s.scopedTails
	}
	slot := index.register(method, internal, entry.order)
	if index == s.scopedTails && slot.plain == nil && slot.actions == nil {
		s.regexRoutes.add(compileScopedTail(s.regexScope, slot, entry.order))
	}
	wildcards := patternWildcards(internal)
	if !slices.Equal(wildcards, slot.wildcardNames) {
		entry.wildcards = wildcards
		entry.pattern = pattern
	}
	if scope := s.regexScope; scope != nil {
		entry.pattern = scope.template + strings.TrimPrefix(pattern, method+" ")
		if method != "" {
			entry.pattern = method + " " + entry.pattern
		}
	}
	if action == "" {
		if slot.plain == nil {
			slot.plain = &entry
		}
		return
	}
	if slot.actions == nil {
		s.native.hasActions = true
		slot.actions = make(map[string]*routeEntry)
	}
	if _, exists := slot.actions[action]; !exists {
		slot.actions[action] = &entry
	}
}

type routeEntry struct {
	order     int
	pattern   string // selected pattern when wildcard names differ from the mux registration
	prepare   func(*http.Request) (*http.Request, bool)
	template  string
	handler   http.Handler
	wildcards []string // non-nil only when wildcard names differ from slot.wildcardNames
}

type routeSlot struct {
	methodBit     uint64
	host          string
	mux           *http.ServeMux
	method        string
	pattern       string
	wildcardNames []string
	plain         *routeEntry
	actions       map[string]*routeEntry
}

func (s *routeSlot) lastWildcard() string {
	if len(s.wildcardNames) == 0 {
		return ""
	}
	return s.wildcardNames[len(s.wildcardNames)-1]
}

func (s *routeSlot) selectEntry(raw string) (*routeEntry, string) {
	if s.actions != nil {
		if i := strings.LastIndexByte(raw, ':'); i >= 0 && i < len(raw)-1 {
			if i == 0 && !strings.HasSuffix(s.pattern, "...}") {
				return nil, ""
			}
			if found, ok := s.actions[raw[i+1:]]; ok {
				return found, raw[:i]
			}
			return nil, ""
		}
	}
	return s.plain, raw
}

func (s *routeSlot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Only the native matcher receives a scope-relative URL.
	if sw, ok := w.(*statusWriter); ok && sw.srv.regexScope != nil {
		r.URL = sw.req.URL
	}
	last := s.lastWildcard()
	entry, resource := s.selectEntry(r.PathValue(last))
	if entry == nil {
		r.Pattern = ""
		http.NotFound(w, r)
		return
	}
	if s.actions != nil && last != "" {
		r.SetPathValue(last, resource)
	}
	if n := len(entry.wildcards); n == 1 {
		if entry.wildcards[0] != s.wildcardNames[0] {
			r.SetPathValue(entry.wildcards[0], r.PathValue(s.wildcardNames[0]))
		}
	} else if n > 1 {
		vals := make([]string, n)
		for i := range n {
			vals[i] = r.PathValue(s.wildcardNames[i])
		}
		for i, name := range entry.wildcards {
			if name != s.wildcardNames[i] {
				r.SetPathValue(name, vals[i])
			}
		}
	}
	if entry.pattern != "" {
		r.Pattern = entry.pattern
	}
	entry.serve(w, r)
}

func (entry *routeEntry) serve(w http.ResponseWriter, r *http.Request) {
	if entry.prepare != nil {
		prepared, ok := entry.prepare(r)
		if !ok {
			r.Pattern = ""
			http.NotFound(w, r)
			return
		}
		r = prepared
	}
	if r.Context().Value(routeVarsCtxKey{}) == nil {
		r = r.WithContext(context.WithValue(r.Context(), routeVarsCtxKey{}, &requestVars{}))
	}
	if sw, ok := w.(*statusWriter); ok {
		sw.matched = true
	}
	if tr, ok := transport.FromServerContext(r.Context()); ok {
		if htr, ok := tr.(*Transport); ok {
			htr.request = r
			htr.operation = entry.template
			htr.pathTemplate = entry.template
		}
	}
	entry.handler.ServeHTTP(w, r)
}

func (s *Server) transportHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var (
			ctx    context.Context
			cancel context.CancelFunc
		)
		// Native gRPC keeps its RPC deadline, including for long-lived streams.
		if s.timeout > 0 && !s.isNativeGRPC(req) {
			ctx, cancel = context.WithTimeout(req.Context(), s.timeout)
		} else {
			ctx, cancel = context.WithCancel(req.Context())
		}
		defer cancel()

		tr := &Transport{
			operation:    unmatchedOperation,
			pathTemplate: unmatchedOperation,
			replyHeader:  headerCarrier(w.Header()),
			request:      req,
			response:     w,
		}
		if s.endpoint != nil {
			tr.endpoint = s.endpoint.String()
		}
		parent, _ := transport.FromServerContext(ctx)
		if _, nested := parent.(*Transport); nested {
			// Forwarding an HTTP request starts a new route match. Keep the
			// outer request's path captures and mutable Vars map independent.
			ctx = context.WithValue(ctx, routeVarsCtxKey{}, nil)
			tr.request = req.Clone(transport.NewServerContext(ctx, tr))
			tr.request.Pattern = ""
		} else {
			tr.request = req.WithContext(transport.NewServerContext(ctx, tr))
		}
		next.ServeHTTP(w, tr.request)
	})
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	if s.isNativeGRPC(r) {
		s.grpcHandler.ServeHTTP(w, r)
		return
	}
	sw := &statusWriter{ResponseWriter: w, srv: s, req: r}
	if s.cleanRegexPath(sw, r) {
		return
	}
	if scope := s.regexScope; scope != nil {
		captures, scopeLen := scope.matchPrefix(r.URL.Path)
		if captures == nil {
			http.NotFound(sw, r)
		} else {
			for i, name := range scope.fields {
				r.SetPathValue(name, captures[i+1])
			}
			s.dispatchScoped(sw, r, scopeLen)
		}
	} else if s.scope != nil {
		s.scope.ServeHTTP(sw, r)
	} else {
		s.dispatch(sw, r)
	}
	sw.finish()
}

func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	s.dispatchScoped(w, r, 0)
}

func (s *Server) dispatchScoped(w http.ResponseWriter, r *http.Request, scopeLen int) {
	r.Pattern = "" // A prefix match alone is not a business route.
	for _, hr := range s.headerRoutes {
		values := r.Header.Values(hr.key)
		if values != nil && (hr.val == "" || slices.Contains(values, hr.val)) {
			if tr, ok := transport.FromServerContext(r.Context()); ok {
				if htr, ok := tr.(*Transport); ok {
					htr.operation = headerOperation
					htr.pathTemplate = headerOperation
				}
			}
			if sw, ok := w.(*statusWriter); ok {
				sw.matched = true
			}
			hr.handler.ServeHTTP(w, r)
			return
		}
	}
	s.serveRoutes(w, r, scopeLen)
}

type statusWriter struct {
	http.ResponseWriter
	srv         *Server
	req         *http.Request
	matched     bool
	wroteHeader bool
	status      int
	suppressed  bool
	allow       string
}

func (w *statusWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.wroteHeader = true
	w.status = code
	unmatched := !w.matched
	suppress := code == http.StatusNotFound && w.srv.notFound != nil
	suppress = suppress || (code == http.StatusMethodNotAllowed && w.srv.methodNotAllowed != nil)
	if suppress && unmatched {
		if code == http.StatusMethodNotAllowed {
			w.allow = w.Header().Get("Allow")
		}
		w.suppressed = true
		return
	}
	if unmatched && (code == http.StatusTemporaryRedirect || code == http.StatusPermanentRedirect) {
		code = http.StatusMovedPermanently
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.suppressed {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusWriter) finish() {
	if !w.suppressed {
		return
	}
	var custom http.Handler
	switch w.status {
	case http.StatusNotFound:
		custom = w.srv.notFound
	case http.StatusMethodNotAllowed:
		custom = w.srv.methodNotAllowed
	}
	w.Header().Del("Content-Type")
	w.Header().Del("Content-Length")
	w.Header().Del("X-Content-Type-Options")
	if w.status == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", w.allow)
	}
	dw := &deferredWriter{ResponseWriter: w.ResponseWriter, code: w.status, allow: w.allow}
	custom.ServeHTTP(dw, w.req)
	dw.finish()
}

func (w *statusWriter) Flush() { _ = w.FlushError() }
func (w *statusWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err == nil && !w.wroteHeader {
		w.wroteHeader = true
		w.status = http.StatusOK
	}
	return err
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type deferredWriter struct {
	http.ResponseWriter
	code  int
	allow string
	wrote bool
}

func (w *deferredWriter) WriteHeader(_ int) {
	if w.wrote {
		return
	}
	w.wrote = true
	if w.code == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", w.allow)
	}
	w.ResponseWriter.WriteHeader(w.code)
}

func (w *deferredWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(w.code)
	}
	return w.ResponseWriter.Write(p)
}

func (w *deferredWriter) finish() {
	if !w.wrote {
		w.WriteHeader(w.code)
	}
}

// Flush must commit the routing status (and Allow for 405) before the
// underlying writer can implicitly send 200.
func (w *deferredWriter) FlushError() error {
	w.WriteHeader(w.code)
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *deferredWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) Endpoint() (*url.URL, error) {
	if err := s.listenAndEndpoint(); err != nil {
		return nil, err
	}
	return s.endpoint, nil
}

func (s *Server) Start(ctx context.Context) error {
	s.frozen.Store(true)
	if err := s.listenAndEndpoint(); err != nil {
		return err
	}
	s.BaseContext = func(net.Listener) context.Context { return ctx }
	log.Info("[HTTP] server listening", "addr", s.lis.Addr().String())
	var err error
	if s.tlsConf != nil {
		err = s.ServeTLS(s.lis, "", "")
	} else {
		err = s.Serve(s.lis)
	}
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) Stop(ctx context.Context) error {
	log.Info("[HTTP] server stopping")
	err := s.Shutdown(ctx)
	if err != nil && ctx.Err() != nil {
		log.Warn("[HTTP] server couldn't stop gracefully in time, doing force stop")
		err = s.Close()
	}
	return err
}

func (s *Server) listenAndEndpoint() error {
	if s.lis == nil {
		lis, err := net.Listen(s.network, s.address)
		if err != nil {
			s.err = err
			return err
		}
		s.lis = lis
	}
	if s.endpoint == nil {
		addr, err := host.Extract(s.address, s.lis)
		if err != nil {
			s.err = err
			return err
		}
		s.endpoint = endpoint.NewEndpoint(endpoint.Scheme("http", s.tlsConf != nil), addr)
	}
	return s.err
}
