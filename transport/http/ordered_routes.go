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
	root       routeNode
	endings    map[int]map[string]bool // depth -> possible final literal; "" denotes a wildcard
	hasSubtree bool
	groups     map[string]*http.ServeMux
	// Only eligible when one mux can decide every match, including 405.
	direct     *http.ServeMux
	hasActions bool
}

type routeNode struct {
	// Registrations are append-only, so the first route through this node
	// is a lower bound for every candidate below it.
	first                 int
	hasHead               bool
	literals              map[string]*routeNode
	wildcard              *routeNode
	exact, slash, subtree []*routeSlot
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
	node := &idx.root
	node.hasHead = node.hasHead || method == http.MethodHead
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
		node.hasHead = node.hasHead || method == http.MethodHead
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
	slot := &routeSlot{method: method, pattern: pattern, host: host, mux: mux, wildcardNames: patternWildcards(pattern)}
	mux.Handle(pattern, slot)
	if list == &node.subtree {
		idx.hasSubtree = true
	} else {
		// Reject a deep miss before visiting a tree of overlapping branches.
		exact := strings.TrimSuffix(path, "/{$}")
		depth := strings.Count(exact, "/")
		last := exact[strings.LastIndexByte(exact, '/')+1:]
		if strings.HasPrefix(last, "{") {
			last = ""
		}
		if idx.endings == nil {
			idx.endings = make(map[int]map[string]bool)
		}
		if idx.endings[depth] == nil {
			idx.endings[depth] = make(map[string]bool)
		}
		idx.endings[depth][unescapeSegment(last)] = true
	}
	*list = append(*list, slot)
	return slot
}

func (idx *nativeIndex) possible(path string) bool {
	if idx.hasSubtree {
		return true
	}
	path = strings.TrimSuffix(path, "/")
	endings := idx.endings[strings.Count(path, "/")]
	if endings == nil {
		return false
	}
	return endings[""] || endings[unescapeSegment(path[strings.LastIndexByte(path, '/')+1:])]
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
	if m.entry != nil {
		return
	}
	m.allow = append(m.allow, method)
	if method == http.MethodGet {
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

// Explicit slash twins share a node. Prefer the requested spelling there;
// aliases from other branches compete by registration order.
func (node *routeNode) match(m *routeMatch, path, last string) {
	if m.entry != nil && m.precedes(node.first, m.method == http.MethodHead && node.hasHead) {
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

func (s *Server) serveRoutes(w http.ResponseWriter, r *http.Request) {
	// A single exact layout has no ordered competition. An action still
	// needs the index to reject invalid suffixes before computing Allow.
	if s.native.direct != nil && !s.native.hasActions && s.regexRoutes.root == nil &&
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
	if s.native.possible(path) {
		s.native.root.match(&match, path, "")
	}
	if s.regexRoutes.root != nil {
		if target := s.regexRoutes.match(r, &match); target != "" {
			http.Redirect(w, r, target, http.StatusMovedPermanently)
			return
		}
	}
	switch {
	case match.redirect:
		if match.regex != nil {
			// Regexes match the decoded path, including a final %2F.
			// Re-escape the edited path exactly once when building Location.
			path = (&url.URL{Path: r.URL.Path}).EscapedPath()
		}
		loc := strings.TrimSuffix(path, "/")
		if loc == path {
			loc += "/"
		}
		if r.URL.RawQuery != "" {
			loc += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, loc, http.StatusMovedPermanently)
	case match.regex != nil:
		match.regex.serveMatch(w, r, match.captures)
	case match.mux != nil:
		match.mux.ServeHTTP(w, r)
	case match.actionMiss || len(match.allow) == 0:
		http.NotFound(w, r)
	default:
		slices.Sort(match.allow)
		w.Header().Set("Allow", strings.Join(slices.Compact(match.allow), ", "))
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
