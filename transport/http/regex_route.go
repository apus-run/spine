package http

import (
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
)

const segmentExpression = "[^/]+"

// regexMatch collects the best RE2 regex route match and allowed methods.
type regexMatch struct {
	method       string
	route        *regexRoute
	captures     []string
	redirect     bool
	explicitHead bool
	allow        []string
}

func (m *regexMatch) accepts(method string) bool {
	return method == "" || method == m.method || (method == http.MethodGet && m.method == http.MethodHead)
}

func (m *regexMatch) precedes(order int, explicitHead bool) bool {
	if m.route == nil {
		return false
	}
	if m.explicitHead != explicitHead {
		return m.explicitHead
	}
	return m.route.order <= order
}

func (m *regexMatch) allowMethod(method string) {
	if m.route != nil || slices.Contains(m.allow, method) {
		return
	}
	m.allow = append(m.allow, method)
	if method == http.MethodGet && !slices.Contains(m.allow, http.MethodHead) {
		m.allow = append(m.allow, http.MethodHead)
	}
}

// The index only rules out impossible candidates. The compiled full-path
// expression remains responsible for validation and capture semantics.
type regexIndex struct {
	root    *regexNode
	exact   map[string]bool
	dynamic bool // some namespaces require testing the complete route
}

type regexNode struct {
	literals        map[string]*regexNode
	wildcard        *regexNode
	routes          []*regexRoute
	anchors         *regexAnchor
	namespace       bool
	completeShape   bool
	partialPrefixes *regexAnchor
	first           int
	hasHead         bool
}

func (idx *regexIndex) add(route *regexRoute) {
	if idx.root == nil {
		idx.root = &regexNode{first: route.order}
		idx.exact = make(map[string]bool)
	}
	idx.exact[route.method+" "+route.template] = true
	node := idx.root
	node.hasHead = node.hasHead || route.method == http.MethodHead
	literal, _, _ := strings.Cut(route.template, "{")
	for _, part := range route.prefix {
		if part == "" {
			if node.wildcard == nil {
				node.wildcard = &regexNode{first: route.order}
			}
			node = node.wildcard
		} else {
			if node.literals == nil {
				node.literals = make(map[string]*regexNode)
			}
			if node.literals[part] == nil {
				node.literals[part] = &regexNode{first: route.order}
			}
			node = node.literals[part]
		}
		node.hasHead = node.hasHead || route.method == http.MethodHead
	}
	// A required suffix narrows a dynamic namespace. Check the whole
	// indexed expression instead of claiming every sibling of /api/.
	if len(route.fields) == 1 && strings.HasSuffix(strings.TrimSuffix(route.template, "/"), "}") {
		idx.addNamespace(literal)
	} else {
		idx.dynamic = true
		if route.complete && literal != "/" {
			node.completeShape = true
		}
	}
	route.prefix = nil
	if len(route.anchors) != 0 {
		if node.anchors == nil {
			node.anchors = new(regexAnchor)
		}
		node.anchors.add(route)
		route.anchors = nil
		return
	}
	// F9: detect unreachable same-shape route shadowed by an earlier
	// unconstrained catch-all regex on the exact same node and method.
	for _, existing := range node.routes {
		if existing.unconstrained && existing.method == route.method && existing.shape == route.shape {
			loc := callerLocation()
			panic(fmt.Sprintf("http: unreachable route %q at %s: shadowed by earlier unconstrained route %q", route.template, loc, existing.template))
		}
	}
	node.routes = append(node.routes, route)
}

// Only a literal mount can claim a namespace before the method and
// constraints match. For "/img-{id}" the partial segment is significant.
// A leading variable alone must never claim the entire native tree.
func (idx *regexIndex) addNamespace(literal string) {
	if literal == "/" {
		idx.dynamic = true
		return
	}
	node := idx.root
	rest := strings.TrimPrefix(literal, "/")
	for node != nil {
		part, tail, more := strings.Cut(rest, "/")
		if !more {
			if part == "" {
				node.namespace = true
			} else {
				if node.partialPrefixes == nil {
					node.partialPrefixes = new(regexAnchor)
				}
				node.partialPrefixes.insert(part).namespace = true
			}
			return
		}
		node = node.literals[part]
		rest = tail
	}
}

func (idx *regexIndex) covers(p string) bool {
	node := idx.root
	for rest := p; node != nil && strings.HasPrefix(rest, "/"); {
		if node.namespace {
			return true
		}
		rest = rest[1:]
		part, _, _ := strings.Cut(rest, "/")
		n := node.partialPrefixes
		for i := 0; n != nil && i < len(part); i++ {
			n = n.next[part[i]]
			if n != nil && n.namespace {
				return true
			}
		}
		node = node.literals[part]
		rest = rest[len(part):]
	}
	if !idx.dynamic {
		return false
	}
	var probe regexMatch
	idx.root.match(&probe, p, p, idx.exact)
	return probe.route != nil || len(probe.allow) != 0
}

func (node *regexNode) coversShape(escaped string) bool {
	if node == nil {
		return false
	}
	if escaped == "" || escaped == "/" {
		return node.completeShape
	}
	if escaped[0] != '/' {
		return false
	}
	part, _, _ := strings.Cut(escaped[1:], "/")
	rest := escaped[1+len(part):]
	return node.literals[unescapeSegment(part)].coversShape(rest) || node.wildcard.coversShape(rest)
}

func (s *Server) cleanRegexPath(w http.ResponseWriter, r *http.Request) bool {
	idx := &s.regexRoutes
	if s.regexScope == nil && (idx.root == nil || r.URL.RawPath == "") {
		return false
	}
	if r.Method == http.MethodConnect || !needsCanonicalPath(r.URL.Path) {
		return false
	}
	decoded := r.URL.Path
	clean := path.Clean(decoded)
	if clean != "/" && strings.HasSuffix(decoded, "/") {
		clean += "/"
	}
	if s.regexScope == nil && !idx.covers(decoded) && !idx.covers(clean) && !idx.root.coversShape(r.URL.EscapedPath()) {
		return false
	}
	target := (&url.URL{Path: clean, RawQuery: r.URL.RawQuery}).String()
	http.Redirect(w, r, target, http.StatusMovedPermanently)
	return true
}

func (node *regexNode) match(best *regexMatch, p, rest string, exact map[string]bool) {
	if best.precedes(node.first, best.method == http.MethodHead && node.hasHead) {
		return
	}
	if len(node.routes) != 0 {
		best.matchRegex(node.routes, p, exact)
	}
	if node.anchors != nil {
		node.anchors.match(best, p, rest, exact)
	}
	if rest == "" || rest[0] != '/' {
		return
	}
	seg, _, _ := strings.Cut(rest[1:], "/")
	rest = rest[1+len(seg):]
	literal, wildcard := node.literals[seg], node.wildcard
	if wildcard != nil && (literal == nil || wildcard.first < literal.first) {
		wildcard.match(best, p, rest, exact)
		wildcard = nil
	}
	if literal != nil {
		literal.match(best, p, rest, exact)
	}
	if wildcard != nil {
		wildcard.match(best, p, rest, exact)
	}
}

func (best *regexMatch) matchRegex(routes []*regexRoute, p string, exact map[string]bool) {
	for _, route := range routes {
		if best.method != http.MethodHead && best.route != nil && best.route.order < route.order {
			break
		}
		head := route.method == http.MethodHead
		if best.precedes(route.order, head) {
			continue
		}
		redirect := route.strict && p != "/" && strings.HasSuffix(p, "/") != strings.HasSuffix(route.template, "/")
		if redirect && exact[route.twin] {
			continue
		}
		if !best.accepts(route.method) {
			if best.route == nil && route.re.MatchString(p) {
				best.allowMethod(route.method)
			}
			continue
		}
		captures := route.re.FindStringSubmatch(p)
		if captures == nil {
			continue
		}
		best.route, best.captures = route, captures
		best.explicitHead, best.redirect = head, redirect
	}
}

// canMatchSlash reports whether a parsed regex constraint can match '/'.
func canMatchSlash(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true
	case syntax.OpLiteral:
		return slices.Contains(re.Rune, '/')
	case syntax.OpCharClass:
		for i := 0; i < len(re.Rune); i += 2 {
			if re.Rune[i] <= '/' && '/' <= re.Rune[i+1] {
				return true
			}
		}
	}
	return slices.ContainsFunc(re.Sub, canMatchSlash)
}

// regexRoute represents a route whose path requires RE2 matching (colon
// constraints, embedded segment variables, or cross-segment regexes).
type regexRoute struct {
	routeEntry
	complete      bool // every segment has an entry in the forward index
	unconstrained bool // true when all variables are unconstrained (e.g. [^/]+ or .*)
	shape         string
	method        string
	re            *regexp.Regexp
	fields        []string
	prefix        []string    // complete segments before the first unsupported constraint
	anchors       []anchorKey // required literals beyond the forward index
	strict        bool
	twin          string
}

func needsPathRegexp(tpl string) bool {
	for {
		start := strings.IndexByte(tpl, '{')
		if start < 0 {
			return false
		}
		end := varEnd(tpl[start:])
		if end < 0 {
			return true
		}
		_, _, sep := cutVar(tpl[start+1 : start+end])
		if sep == ':' || (start > 0 && tpl[start-1] != '/') {
			return true
		}
		tpl = tpl[start+end+1:]
		if tpl != "" && tpl[0] != '/' && (sep != '=' || tpl[0] != ':' || !isIdent(tpl[1:], false)) {
			return true
		}
	}
}

func compileRegexPrefix(tpl string, h http.Handler) *regexRoute {
	route, err := compilePathRegexp("", tpl, routeEntry{template: tpl, handler: h}, false, true)
	if err != nil {
		panic(err)
	}
	return route
}

func compilePathRegexp(method, tpl string, entry routeEntry, strict, prefix bool) (*regexRoute, error) {
	if !strings.HasPrefix(tpl, "/") {
		return nil, fmt.Errorf("invalid route path %q: missing leading slash", tpl)
	}
	route := &regexRoute{method: method, routeEntry: entry, strict: strict, unconstrained: true}
	if strict {
		if strings.HasSuffix(tpl, "/") {
			tpl = strings.TrimSuffix(tpl, "/")
			route.twin = method + " " + tpl
		} else {
			route.twin = method + " " + tpl + "/"
		}
	}
	indexing := true
	var expr, shape strings.Builder
	expr.WriteByte('^')
	for rest := tpl; rest != ""; {
		i := strings.IndexAny(rest, "{}")
		if i < 0 {
			i = len(rest)
		}
		literal := rest[:i]
		shape.WriteString(literal)
		if indexing {
			complete := literal
			if i < len(rest) && !strings.HasSuffix(literal, "/") {
				complete = literal[:strings.LastIndexByte(literal, '/')+1]
				route.anchors = append(route.anchors, anchorKey{literal[len(complete):], true})
				indexing = false
			}
			for part := range strings.SplitSeq(complete, "/") {
				if part != "" {
					route.prefix = append(route.prefix, part)
				}
			}
		} else {
			for _, after, ok := strings.Cut(literal, "/"); ok; {
				var part string
				part, after, ok = strings.Cut(after, "/")
				if part != "" {
					route.anchors = append(route.anchors, anchorKey{part, !ok && i < len(rest)})
				}
			}
		}
		expr.WriteString(regexp.QuoteMeta(literal))
		if i == len(rest) {
			break
		}
		rest = rest[i:]
		end := varEnd(rest)
		if rest[0] != '{' || end < 0 {
			return nil, fmt.Errorf("invalid route path %q: unmatched brace", tpl)
		}
		name, pattern, sep := cutVar(rest[1:end])
		if sep == 0 {
			switch {
			case name == "$" && end+1 == len(rest):
				route.strict = false
				shape.WriteString("{$}")
				rest = rest[end+1:]
				continue
			case strings.HasSuffix(name, "..."):
				if end+1 != len(rest) {
					return nil, fmt.Errorf("invalid route path %q: multi-segment wildcard must be last", tpl)
				}
				name = strings.TrimSuffix(name, "...")
				route.strict = false
				indexing = false
				pattern = ".*"
				shape.WriteString("{_...}")
			default:
				pattern = segmentExpression
				shape.WriteString("{_}")
			}
		}
		if name == "" || pattern == "" {
			return nil, fmt.Errorf("invalid route path %q: missing field or constraint", tpl)
		}
		if sep == ':' {
			parsed, err := syntax.Parse(pattern, syntax.Perl)
			if err != nil {
				return nil, fmt.Errorf("invalid route path %q: %w", tpl, err)
			}
			if pattern != segmentExpression && pattern != ".*" {
				route.unconstrained = false
			}
			if canMatchSlash(parsed) {
				indexing = false
				shape.WriteString("{_...}")
			} else {
				shape.WriteString("{_}")
			}
		}
		if sep == '=' {
			route.unconstrained = false
			indexing = false
			parts := strings.Split(pattern, "/")
			for j, seg := range parts {
				switch seg {
				case "*":
					parts[j] = segmentExpression
				case "**":
					if j != len(parts)-1 || end+1 != len(rest) && rest[end+1] != ':' {
						return nil, fmt.Errorf("invalid route path %q: '**' must be last", tpl)
					}
					parts[j] = ".*"
				default:
					parts[j] = regexp.QuoteMeta(seg)
				}
			}
			pattern = strings.Join(parts, "/")
			shape.WriteString("{_...}")
		}
		if indexing && (end+1 == len(rest) || rest[end+1] == '/') {
			route.prefix = append(route.prefix, "")
		} else {
			indexing = false
		}
		route.fields = append(route.fields, name)
		expr.WriteByte('(')
		expr.WriteString(pattern)
		expr.WriteByte(')')
		rest = rest[end+1:]
	}
	if route.strict {
		expr.WriteString("/?")
	}
	if prefix {
		if !strings.HasSuffix(tpl, "/") {
			expr.WriteString("(?:/|$)")
		}
	} else {
		expr.WriteByte('$')
	}
	re, err := regexp.Compile(expr.String())
	if err != nil {
		return nil, fmt.Errorf("invalid route path %q: %w", tpl, err)
	}
	if re.NumSubexp() != len(route.fields) {
		return nil, fmt.Errorf("invalid route path %q: use non-capturing groups (?:...) in constraints", tpl)
	}
	route.complete = indexing && !prefix
	route.shape = shape.String()
	route.re = re
	return route, nil
}

func (route *regexRoute) matchPrefix(p string) ([]string, int) {
	captures := route.re.FindStringSubmatch(p)
	if captures == nil {
		return nil, 0
	}
	return captures, len(strings.TrimSuffix(captures[0], "/"))
}

// scopeSuffix advances escaped by scopeLen decoded bytes so %2F inside a
// child parameter stays a single ServeMux segment.
func scopeSuffix(escaped string, scopeLen int) string {
	for range scopeLen {
		if len(escaped) == 0 {
			break
		}
		if escaped[0] == '%' && len(escaped) >= 3 {
			escaped = escaped[3:]
		} else {
			escaped = escaped[1:]
		}
	}
	if strings.HasPrefix(escaped, "%") && len(escaped) >= 3 {
		return "/" + escaped[3:]
	}
	if escaped == "" {
		return "/"
	}
	return escaped
}

func relativeRequest(r *http.Request, escaped string) *http.Request {
	return shallowRequestWithPath(r, escaped)
}

func (route *regexRoute) serveMatch(w http.ResponseWriter, r *http.Request, captures []string, scope *regexRoute) {
	vars := make(url.Values, len(route.fields))
	for i, name := range route.fields {
		if scope != nil && slices.Contains(scope.fields, name) {
			value := captures[i+1]
			if i < len(scope.fields) {
				value = r.PathValue(name)
			}
			vars.Set(name, value)
			continue
		}
		vars.Set(name, captures[i+1])
		r.SetPathValue(name, captures[i+1])
	}
	r.Pattern = route.template
	if route.method != "" {
		r.Pattern = route.method + " " + r.Pattern
	}
	route.serve(w, r.WithContext(WithVars(r.Context(), vars)))
}
