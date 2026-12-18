package http

import (
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
)

type slotKey struct {
	method string
	host   string
	shape  string
}

// muxRouter backs Server with a single net/http.ServeMux (Go 1.22+ specificity
// precedence) plus lightweight structural slot merging for AIP-136 :action
// dispatch, wildcard name remapping, and readable conflict diagnostics.
type muxRouter struct {
	mux        *http.ServeMux
	slots      map[slotKey]*routeSlot
	methods    []string
	hasActions bool
}

func (m *muxRouter) ensureInit() {
	if m.mux == nil {
		m.mux = http.NewServeMux()
		m.slots = make(map[slotKey]*routeSlot)
	}
}

func (m *muxRouter) register(method, pattern, template string) *routeSlot {
	m.ensureInit()
	host, shape, prefixSegs, isSubtree := normalizeSlotPattern(method, pattern)
	key := slotKey{method: method, host: host, shape: shape}
	if slot, ok := m.slots[key]; ok {
		// Validate that a differently spelled alias is still a valid ServeMux pattern.
		if slot.pattern != pattern {
			validateServeMuxPattern(pattern, template, slot)
		}
		return slot
	}

	slot := &routeSlot{
		method:        method,
		host:          host,
		pattern:       pattern,
		wildcardNames: patternWildcards(pattern),
		prefixSegs:    prefixSegs,
		isSubtree:     isSubtree,
	}
	m.registerWithDiagnostics(pattern, template, slot)
	m.slots[key] = slot
	if method != "" && !slices.Contains(m.methods, method) {
		m.methods = append(m.methods, method)
	}
	return slot
}

func (m *muxRouter) registerWithDiagnostics(pattern, template string, slot *routeSlot) {
	defer func() {
		if rec := recover(); rec != nil {
			loc := callerLocation()
			panic(fmt.Sprintf("http: route conflict registering %q (pattern %q) at %s: %v", template, pattern, loc, rec))
		}
	}()
	m.mux.Handle(pattern, slot)
}

func validateServeMuxPattern(pattern, template string, slot *routeSlot) {
	defer func() {
		if rec := recover(); rec != nil {
			loc := callerLocation()
			panic(fmt.Sprintf("http: invalid route %q (pattern %q) at %s: %v", template, pattern, loc, rec))
		}
	}()
	http.NewServeMux().Handle(pattern, slot)
}

// normalizeSlotPattern returns the host, canonical structural shape (replacing
// wildcard names with {_} / {_...} and unescaping static literals), the number
// of segments preceding a trailing multi-segment wildcard, and whether the
// pattern is a subtree mount.
func normalizeSlotPattern(method, pattern string) (host, shape string, prefixSegs int, isSubtree bool) {
	p := pattern
	if method != "" {
		p = strings.TrimPrefix(p, method+" ")
	}
	var rest string
	var ok bool
	host, rest, ok = strings.Cut(p, "/")
	if !ok {
		panic("invalid route path: " + p)
	}

	var b strings.Builder
	segIndex := 0
	for seg := range strings.SplitSeq(rest, "/") {
		b.WriteByte('/')
		switch {
		case seg == "{$}":
			b.WriteString("{$}")
		case seg == "":
			isSubtree = true
			prefixSegs = segIndex
		case strings.HasSuffix(seg, "...}"):
			b.WriteString("{_...}")
			isSubtree = true
			prefixSegs = segIndex
		case strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}"):
			b.WriteString("{_}")
		default:
			b.WriteString(unescapeSegment(seg))
		}
		segIndex++
	}
	return host, b.String(), prefixSegs, isSubtree
}

func unescapeSegment(s string) string {
	if strings.Contains(s, "%") {
		if decoded, err := url.PathUnescape(s); err == nil {
			return decoded
		}
	}
	return s
}

func callerLocation() string {
	var pcs [16]uintptr
	n := runtime.Callers(3, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		isInternal := strings.Contains(frame.File, "/src/runtime/") ||
			strings.Contains(frame.File, "/src/net/http/") ||
			(strings.Contains(frame.File, "/transport/http/") && !strings.HasSuffix(frame.File, "_test.go"))
		if !isInternal {
			return fmt.Sprintf("%s:%d", frame.File, frame.Line)
		}
		if !more {
			break
		}
	}
	return "unknown"
}

// slotActionInput extracts the raw value of the slot's final wildcard segment
// from escapedPath so action eligibility can be checked during read-only probing
// before committing execution to mux.ServeHTTP.
func slotActionInput(escapedPath string, slot *routeSlot) string {
	if strings.HasSuffix(slot.pattern, "...}") {
		rest := strings.TrimPrefix(escapedPath, "/")
		for range slot.prefixSegs {
			_, after, ok := strings.Cut(rest, "/")
			if !ok {
				return ""
			}
			rest = after
		}
		return unescapeSegment(rest)
	}
	i := strings.LastIndexByte(escapedPath, '/')
	if i < 0 {
		return unescapeSegment(escapedPath)
	}
	return unescapeSegment(escapedPath[i+1:])
}

func shallowRequestWithPath(r *http.Request, escapedPath string) *http.Request {
	u := *r.URL
	u.Path = unescapeSegment(escapedPath)
	if strings.Contains(escapedPath, "%") {
		u.RawPath = escapedPath
	} else {
		u.RawPath = ""
	}
	cp := *r
	cp.URL = &u
	return &cp
}

func shallowRequestWithMethod(r *http.Request, method string) *http.Request {
	cp := *r
	cp.Method = method
	return &cp
}

func needsCanonicalPath(p string) bool {
	if strings.Contains(p, "//") {
		return true
	}
	if !strings.Contains(p, "/.") {
		return false
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// serveRoutes dispatches a request using Go 1.22+ ServeMux specificity
// precedence (static > regex > wildcard) while strictly executing matched
// native routes via mux.ServeHTTP so PathValue is always populated by stdlib.
func (s *Server) serveRoutes(w http.ResponseWriter, r *http.Request, scopeLen int) {
	// Fast path: pure native ServeMux without actions, regex routes, scoped
	// regex prefix, or trailing-slash strict-slash check.
	if scopeLen == 0 && s.native.mux != nil && !s.native.hasActions && s.regexRoutes.root == nil &&
		(!s.strictSlash || !strings.HasSuffix(r.URL.Path, "/")) {
		s.native.mux.ServeHTTP(w, r)
		return
	}

	escaped := r.URL.EscapedPath()
	if escaped == "" || escaped[0] != '/' || (r.Method != http.MethodConnect && needsCanonicalPath(escaped)) {
		if s.native.mux != nil {
			s.native.mux.ServeHTTP(w, r)
		} else {
			new(http.ServeMux).ServeHTTP(w, r)
		}
		return
	}

	probeReq := r
	probeEscaped := escaped
	if scopeLen != 0 {
		probeEscaped = scopeSuffix(escaped, scopeLen)
		probeReq = relativeRequest(r, probeEscaped)
	}

	// Layer 1: Read-only probe against the single native ServeMux.
	var (
		nativeMatch      bool
		nativeStatic     bool
		nativeRedirect   bool
		nativeActionMiss bool
	)
	if s.native.mux != nil {
		h, pat := s.native.mux.Handler(probeReq)
		if slot, ok := h.(*routeSlot); ok {
			if slot.actions != nil {
				entry, _ := slot.selectEntry(slotActionInput(probeEscaped, slot))
				if entry != nil {
					nativeMatch = true
				} else {
					nativeActionMiss = true
				}
			} else if slot.plain != nil {
				nativeMatch = true
			}
			nativeStatic = len(slot.wildcardNames) == 0 && !slot.isSubtree
		} else if pat != "" {
			nativeRedirect = true
		}
	}

	// Static native match always wins (Specificity Precedence: static > regex > wildcard).
	if nativeMatch && nativeStatic {
		s.native.mux.ServeHTTP(w, probeReq)
		return
	}

	// Layer 2: RE2 regex routes (higher specificity than unconstrained wildcards/subtrees).
	var regexRes regexMatch
	if root := s.regexRoutes.root; root != nil {
		regexRes.method = r.Method
		root.match(&regexRes, r.URL.Path, r.URL.Path, s.regexRoutes.exact)
		if regexRes.route != nil && !regexRes.redirect {
			regexRes.route.serveMatch(w, r, regexRes.captures, s.regexScope)
			return
		}
	}

	// Execute matched native wildcard/subtree route through mux.ServeHTTP (F8).
	if nativeMatch {
		s.native.mux.ServeHTTP(w, probeReq)
		return
	}

	// Native ServeMux redirect (e.g. /tree -> /tree/ or /api -> /api/).
	if nativeRedirect {
		s.native.mux.ServeHTTP(w, probeReq)
		return
	}

	// Regex StrictSlash redirect.
	if regexRes.route != nil && regexRes.redirect {
		loc := (&url.URL{Path: r.URL.Path}).EscapedPath()
		loc = toggleTrailingSlash(loc)
		if r.URL.RawQuery != "" {
			loc += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, loc, http.StatusMovedPermanently)
		return
	}

	// Layer 3: StrictSlash trailing-slash redirect probe for native routes.
	if s.strictSlash && r.URL.Path != "/" && s.native.mux != nil {
		altEscaped := toggleTrailingSlash(probeEscaped)
		altReq := shallowRequestWithPath(probeReq, altEscaped)
		if altH, _ := s.native.mux.Handler(altReq); altH != nil {
			if altSlot, ok := altH.(*routeSlot); ok {
				okEntry := altSlot.plain != nil
				if altSlot.actions != nil {
					entry, _ := altSlot.selectEntry(slotActionInput(altEscaped, altSlot))
					okEntry = entry != nil
				}
				if okEntry {
					loc := toggleTrailingSlash(escaped)
					if r.URL.RawQuery != "" {
						loc += "?" + r.URL.RawQuery
					}
					http.Redirect(w, r, loc, http.StatusMovedPermanently)
					return
				}
			}
		}
	}

	// Layer 4: Accurate 404 vs 405 Allow.
	if !s.native.hasActions && s.regexRoutes.root == nil && s.native.mux != nil {
		s.native.mux.ServeHTTP(w, probeReq)
		return
	}

	if nativeActionMiss {
		http.NotFound(w, r)
		return
	}
	allow := s.allowedMethods(probeReq, probeEscaped, regexRes.allow)
	if len(allow) == 0 {
		http.NotFound(w, r)
		return
	}
	slices.Sort(allow)
	w.Header().Set("Allow", strings.Join(allow, ", "))
	http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
}

func (s *Server) allowedMethods(probeReq *http.Request, probeEscaped string, regexAllow []string) []string {
	var allow []string
	addAllow := func(method string) {
		if !slices.Contains(allow, method) {
			allow = append(allow, method)
		}
		if method == http.MethodGet && !slices.Contains(allow, http.MethodHead) {
			allow = append(allow, http.MethodHead)
		}
	}
	for _, m := range regexAllow {
		addAllow(m)
	}
	if s.native.mux == nil {
		return allow
	}
	for _, method := range s.native.methods {
		if method == probeReq.Method {
			continue
		}
		h, _ := s.native.mux.Handler(shallowRequestWithMethod(probeReq, method))
		slot, ok := h.(*routeSlot)
		if !ok {
			continue
		}
		if slot.actions != nil {
			if entry, _ := slot.selectEntry(slotActionInput(probeEscaped, slot)); entry != nil {
				addAllow(method)
			}
		} else if slot.plain != nil {
			addAllow(method)
		}
	}
	return allow
}

func toggleTrailingSlash(p string) string {
	if strings.HasSuffix(p, "/") {
		if len(p) > 1 {
			return p[:len(p)-1]
		}
		return p
	}
	return p + "/"
}
