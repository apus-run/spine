package http

import (
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// The index narrows a request to the literal and wildcard branches it can
// actually reach. ServeMux validates native patterns and populates captures
// only for the winning route. Its groups are never scanned at request time.
type nativeIndex struct {
	root    routeNode
	methods map[string]uint64
	groups  map[string]*http.ServeMux
	// Only eligible when one mux can decide every match, including 405.
	direct     *http.ServeMux
	hasActions bool
}

type routeNode struct {
	// Registrations are append-only, so the first route through this node
	// is a lower bound for every candidate below it.
	first                 int
	hasHead               bool
	methods               uint64
	endings               routeEndings
	literals              map[string]*routeNode
	wildcard              *routeNode
	exact, slash, subtree []*routeSlot
}

// A subtree mount relaxes the checks on its own ancestors.
type routeEnding struct {
	depth   int    // -1 for a subtree
	literal string // empty for an unconstrained final segment
}

// Most branches have just one ending. Keep that case inline, and retain
// every additional (depth, literal) pair instead of dropping both checks.
// A wildcard only relaxes the literal test at its own depth.
type routeEndings struct {
	first routeEnding
	tail  string // mandatory consecutive literal suffix, including segment boundary
	more  map[routeEnding]struct{}
}

func (ends *routeEndings) add(end routeEnding) {
	if ends.first.depth < 0 || ends.first == end {
		return
	}
	if end.depth < 0 {
		ends.first, ends.more = end, nil
		return
	}
	if ends.more == nil {
		ends.more = make(map[routeEnding]struct{})
	}
	ends.more[end] = struct{}{}
}

func (ends *routeEndings) accepts(end routeEnding) bool {
	first := ends.first
	if first.depth < 0 || first.depth == end.depth && (first.literal == "" || first.literal == end.literal) {
		return true
	}
	if ends.more == nil {
		return false
	}
	if _, ok := ends.more[end]; ok {
		return true
	}
	_, ok := ends.more[routeEnding{depth: end.depth}]
	return ok
}

func endingFor(path string) routeEnding {
	path = strings.TrimSuffix(path, "/")
	return routeEnding{strings.Count(path, "/"), unescapeSegment(path[strings.LastIndexByte(path, '/')+1:])}
}

// A bit is set in the request only after a real path/host/action match
// proves that this method is allowed. Never skip a methodless registration
// or an overflow method. They share the reserved high bit.
const (
	indexedMethods        = 63
	unprunable     uint64 = 1 << indexedMethods
)

func (idx *nativeIndex) methodBit(method string) uint64 {
	if method == "" {
		return unprunable
	}
	if bit := idx.methods[method]; bit != 0 {
		return bit
	}
	if len(idx.methods) >= indexedMethods {
		return unprunable
	}
	if idx.methods == nil {
		idx.methods = make(map[string]uint64)
	}
	bit := uint64(1) << len(idx.methods)
	idx.methods[method] = bit
	return bit
}

// Keep the longest complete static suffix shared by a branch. The
// depth/last-segment set remains useful when that suffix is empty.
func commonTail(a, b string) string {
	if a == b {
		return a
	}
	n := 0
	for n < len(a) && n < len(b) && a[len(a)-1-n] == b[len(b)-1-n] {
		n++
	}
	shared := a[len(a)-n:]
	if i := strings.IndexByte(shared, '/'); i >= 0 {
		return shared[i:]
	}
	return ""
}

func (node *routeNode) include(bit uint64, head bool, end routeEnding, tail string) {
	if node.methods == 0 {
		node.endings.first = end
		node.endings.tail = tail
	} else {
		node.endings.add(end)
		node.endings.tail = commonTail(node.endings.tail, tail)
	}
	node.methods |= bit
	node.hasHead = node.hasHead || head
}

func unescapeSegment(s string) string {
	if strings.Contains(s, "%") {
		if decoded, err := url.PathUnescape(s); err == nil {
			return decoded
		}
	}
	return s
}

// Decode each literal separately, as ServeMux does, keeping an escaped
// separator inside its segment and a quoted brace distinct from a wildcard.
func (idx *nativeIndex) register(method, pattern string, order int) *routeSlot {
	path := strings.TrimPrefix(pattern, method+" ")
	host, rest, ok := strings.Cut(path, "/")
	if !ok {
		panic("invalid route path: " + path)
	}
	exact := strings.TrimSuffix(path, "/{$}")
	end := endingFor(exact)
	if strings.HasSuffix(path, "/") || strings.HasSuffix(path, "...}") {
		end = routeEnding{depth: -1}
	} else if strings.HasSuffix(exact, "}") {
		end.literal = ""
	}
	var tail string
	if end.literal != "" {
		literalPath := strings.TrimPrefix(exact, host)
		tail = literalPath[strings.LastIndexByte(literalPath, '}')+1:]
		if len(tail) <= len(end.literal)+1 || strings.Contains(tail, "%") {
			tail = ""
		}
	}
	bit := idx.methodBit(method)
	node := &idx.root
	node.include(bit, method == http.MethodHead, end, tail)
	var shape strings.Builder
	shape.WriteString(method)
	shape.WriteByte(' ')
	list := &node.exact
	for seg := range strings.SplitSeq(rest, "/") {
		switch {
		case seg == "{$}":
			shape.WriteByte('$')
			list = &node.slash
		case seg == "" || strings.HasSuffix(seg, "...}"):
			shape.WriteByte('m')
			list = &node.subtree
		case strings.HasPrefix(seg, "{"):
			shape.WriteByte('w')
			if node.wildcard == nil {
				node.wildcard = &routeNode{first: order}
			}
			node = node.wildcard
			list = &node.exact
		default:
			shape.WriteByte('l')
			seg = unescapeSegment(seg)
			if node.literals == nil {
				node.literals = make(map[string]*routeNode)
			}
			if node.literals[seg] == nil {
				node.literals[seg] = &routeNode{first: order}
			}
			node = node.literals[seg]
			list = &node.exact
		}
		node.include(bit, method == http.MethodHead, end, tail)
	}
	for _, slot := range *list {
		if slot.method == method && slot.host == host {
			// A differently spelled alias must still be valid on its own.
			if slot.pattern != pattern {
				http.NewServeMux().Handle(pattern, slot)
			}
			return slot
		}
	}
	key := shape.String()
	if idx.groups == nil {
		idx.groups = make(map[string]*http.ServeMux)
	}
	mux := idx.groups[key]
	if mux == nil {
		mux = http.NewServeMux()
		idx.groups[key] = mux
		idx.direct = nil
		if len(idx.groups) == 1 && list == &node.exact {
			idx.direct = mux
		}
	}
	slot := &routeSlot{method: method, methodBit: bit, pattern: pattern, host: host, mux: mux, wildcardNames: patternWildcards(pattern)}
	mux.Handle(pattern, slot)
	*list = append(*list, slot)
	return slot
}

// routeMatch collects the best eligible handler and the methods whose
// constraints matched. An explicit HEAD wins over an implicit GET.
type routeMatch struct {
	method, host                       string
	strict                             bool
	entry                              *routeEntry
	mux                                *http.ServeMux
	regex                              *regexRoute
	captures                           []string
	redirect, explicitHead, actionMiss bool
	allow                              []string
	seen                               uint64
	ending                             routeEnding
	literalPath                        string // escaped requests use segment checks instead
}

func (m *routeMatch) accepts(method string) bool {
	return method == "" || method == m.method || (method == http.MethodGet && m.method == http.MethodHead)
}

func (m *routeMatch) precedes(order int, explicitHead bool) bool {
	if m.entry == nil {
		return false
	}
	if m.explicitHead != explicitHead {
		return m.explicitHead
	}
	return m.entry.order <= order
}

func (m *routeMatch) allowMethod(method string) {
	if m.entry != nil || slices.Contains(m.allow, method) {
		return
	}
	m.allow = append(m.allow, method)
	if method == http.MethodGet && !slices.Contains(m.allow, http.MethodHead) {
		m.allow = append(m.allow, http.MethodHead)
	}
}

func (m *routeMatch) consider(slots []*routeSlot, raw string, redirect bool) bool {
	matched := false
	for _, slot := range slots {
		if slot.host != "" && slot.host != m.host {
			continue
		}
		entry, _ := slot.selectEntry(raw)
		if entry == nil {
			if !redirect && m.accepts(slot.method) {
				m.actionMiss = true
			}
			continue
		}
		if !m.accepts(slot.method) {
			m.allowMethod(slot.method)
			m.seen |= slot.methodBit &^ unprunable
			continue
		}
		matched = true
		head := slot.method == http.MethodHead
		if m.precedes(entry.order, head) {
			continue
		}
		m.entry, m.mux, m.explicitHead, m.redirect = entry, slot.mux, head, redirect
	}
	return matched
}

func (node *routeNode) matchPath(m *routeMatch, path string, end routeEnding) {
	m.ending = end
	m.literalPath = ""
	if !strings.Contains(path, "%") {
		m.literalPath = strings.TrimSuffix(path, "/")
	}
	node.match(m, path, "")
}

// Explicit slash twins share a node. Prefer the requested spelling there;
// aliases from other branches compete by registration order.
func (node *routeNode) match(m *routeMatch, path, last string) {
	if node.methods&^m.seen == 0 || !node.endings.accepts(m.ending) {
		return
	}
	if m.entry != nil && m.precedes(node.first, m.method == http.MethodHead && node.hasHead) {
		return
	}
	// Only test at forks, before exploring both overlapping branches.
	if node.endings.tail != "" && node.wildcard != nil && len(node.literals) != 0 && m.literalPath != "" && !strings.HasSuffix(m.literalPath, node.endings.tail) {
		return
	}
	if path == "" {
		if m.consider(node.exact, last, false) {
			return
		}
		if m.strict {
			m.consider(node.slash, last, true)
		}
		m.consider(node.subtree, "", true)
		return
	}
	subtreeMatch := len(node.subtree) > 0 && m.consider(node.subtree, unescapeSegment(path[1:]), false)
	if path == "/" {
		if !m.consider(node.slash, last, false) && m.strict && !subtreeMatch {
			m.consider(node.exact, last, true)
		}
		return
	}
	part, _, more := strings.Cut(path[1:], "/")
	rest := ""
	if more {
		rest = path[1+len(part):]
	}
	part = unescapeSegment(part)
	literal, wildcard := node.literals[part], node.wildcard
	if part == "" {
		wildcard = nil
	}
	// Visit the most promising branch first, regardless of specificity.
	if wildcard != nil && (literal == nil || wildcard.first < literal.first) {
		wildcard.match(m, rest, part)
		wildcard = nil
	}
	if literal != nil {
		literal.match(m, rest, last)
	}
	if wildcard != nil {
		wildcard.match(m, rest, part)
	}
}

func (s *Server) serveRoutes(w http.ResponseWriter, r *http.Request, scopeLen int) {
	// A single exact layout has no ordered competition. An action still
	// needs the index to reject invalid suffixes before computing Allow.
	if scopeLen == 0 && s.native.direct != nil && !s.native.hasActions && s.regexRoutes.root == nil &&
		(!s.strictSlash || !strings.HasSuffix(r.URL.Path, "/")) {
		s.native.direct.ServeHTTP(w, r)
		return
	}
	path := r.URL.EscapedPath()
	if path == "" || path[0] != '/' || (r.Method != http.MethodConnect && needsCanonicalPath(path)) {
		new(http.ServeMux).ServeHTTP(w, r)
		return
	}
	host := r.Host
	if strings.Contains(host, ":") && r.Method != http.MethodConnect {
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		}
	}
	match := routeMatch{method: r.Method, host: host, strict: s.strictSlash}
	var relative string
	if s.native.root.methods != 0 {
		if scopeLen == 0 {
			s.native.root.matchPath(&match, path, endingFor(path))
		} else {
			relative = s.matchScopedNative(&match, r.URL.Path, path, scopeLen)
		}
	}
	if root := s.regexRoutes.root; root != nil {
		root.match(&match, r.URL.Path, r.URL.Path, s.regexRoutes.exact)
	}
	switch {
	case match.redirect:
		if match.regex != nil && match.regex.slot == nil {
			// Regexes match the decoded path, including a final %2F.
			// Re-escape the edited path exactly once when building Location.
			path = (&url.URL{Path: r.URL.Path}).EscapedPath()
		} else if scopeLen != 0 && match.regex == nil {
			// Canonicalize the regex mount and its separator only. Encoded
			// slashes inside native RPC values remain part of the parameter.
			prefix := strings.TrimSuffix(r.URL.Path, unescapeSegment(relative))
			path = (&url.URL{Path: prefix}).EscapedPath() + relative
		}
		loc := strings.TrimSuffix(path, "/")
		if loc == path {
			loc += "/"
		}
		if r.URL.RawQuery != "" {
			loc += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, loc, http.StatusMovedPermanently)
	case match.regex != nil && match.regex.slot != nil:
		slot := match.regex.slot
		for i, name := range slot.wildcardNames {
			r.SetPathValue(name, match.captures[i])
		}
		slot.ServeHTTP(w, r)
	case match.regex != nil:
		match.regex.serveMatch(w, r, match.captures, s.regexScope)
	case match.mux != nil:
		if scopeLen != 0 {
			r = relativeRequest(r, relative)
		}
		match.mux.ServeHTTP(w, r)
	case match.actionMiss || len(match.allow) == 0:
		http.NotFound(w, r)
	default:
		slices.Sort(match.allow)
		w.Header().Set("Allow", strings.Join(match.allow, ", "))
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func needsCanonicalPath(path string) bool {
	if strings.Contains(path, "//") {
		return true
	}
	if !strings.Contains(path, "/.") {
		return false
	}
	for seg := range strings.SplitSeq(path, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}
