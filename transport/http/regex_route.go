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
	if route.slot == nil {
		idx.exact[route.method+" "+route.template] = true
	}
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
	if route.slot == nil && len(route.fields) == 1 && strings.HasSuffix(strings.TrimSuffix(route.template, "/"), "}") {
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

func (idx *regexIndex) covers(path string) bool {
	node := idx.root
	for rest := path; node != nil && strings.HasPrefix(rest, "/"); {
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
	// Reuse the normal index for leading variables. Either a handler or a
	// method mismatch proves the path is covered, regardless of method.
	var probe routeMatch
	idx.root.match(&probe, path, path, idx.exact)
	return probe.entry != nil || len(probe.allow) != 0
}

// Check the original segment layout before a decoded slash becomes
// another separator. A constraint failure must still redirect a dirty
// /x/{id}/details request, but /x/{id}/assets cannot claim it.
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
	// When RawPath is empty the escaped-path cleaner already sees all
	// separators and dot segments. A regex scope must clean before headers.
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

func (node *regexNode) match(best *routeMatch, path, rest string, exact map[string]bool) {
	if best.precedes(node.first, best.method == http.MethodHead && node.hasHead) {
		return
	}
	if len(node.routes) != 0 {
		best.matchRegex(node.routes, path, exact)
	}
	if node.anchors != nil {
		node.anchors.match(best, path, rest, exact)
	}
	if rest == "" || rest[0] != '/' {
		return
	}
	seg, _, _ := strings.Cut(rest[1:], "/")
	rest = rest[1+len(seg):]
	literal, wildcard := node.literals[seg], node.wildcard
	if wildcard != nil && (literal == nil || wildcard.first < literal.first) {
		wildcard.match(best, path, rest, exact)
		wildcard = nil
	}
	if literal != nil {
		literal.match(best, path, rest, exact)
	}
	if wildcard != nil {
		wildcard.match(best, path, rest, exact)
	}
}

func (best *routeMatch) matchRegex(routes []*regexRoute, path string, exact map[string]bool) {
	for _, route := range routes {
		if best.method != http.MethodHead && best.entry != nil && best.entry.order < route.order {
			break
		}
		head := route.method == http.MethodHead
		if best.precedes(route.order, head) {
			continue
		}
		if route.slot != nil {
			route.matchScopedTail(best, path)
			continue
		}
		redirect := route.strict && path != "/" && strings.HasSuffix(path, "/") != strings.HasSuffix(route.template, "/")
		if redirect && exact[route.twin] {
			continue
		}
		if !best.accepts(route.method) {
			if best.entry == nil && route.re.MatchString(path) {
				best.allowMethod(route.method)
			}
			continue
		}
		captures := route.re.FindStringSubmatch(path)
		if captures == nil {
			continue
		}
		best.entry, best.regex, best.captures = &route.routeEntry, route, captures
		best.explicitHead, best.redirect = head, redirect
	}
}

// A constraint can only be indexed as one segment when every possible
// match excludes '/'. Character classes include escaped and Unicode ranges.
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

// A Gorilla template matches the entire decoded path, not an isolated
// ServeMux segment. RE2 handles separators, adjacent fields and alternation.
type regexRoute struct {
	routeEntry
	complete bool           // every segment has an entry in the forward index
	slot     *routeSlot     // native multi-segment child of a variable-depth scope
	parent   *regexp.Regexp // original prefix expression for parent captures
	boundary *regexp.Regexp // alternative child boundaries for a variable-depth mount
	method   string
	re       *regexp.Regexp
	fields   []string
	prefix   []string    // complete segments before the first unsupported constraint
	anchors  []anchorKey // required literals beyond the forward index
	strict   bool
	twin     string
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
		// A hand-written suffix is a literal part of the Gorilla template.
		// Google resource templates retain their compiled action dispatch.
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
	route := &regexRoute{method: method, routeEntry: entry, strict: strict}
	if strict {
		if strings.HasSuffix(tpl, "/") {
			tpl = strings.TrimSuffix(tpl, "/")
			route.twin = method + " " + tpl
		} else {
			route.twin = method + " " + tpl + "/"
		}
	}
	indexing := true
	variableDepth := false
	var expr strings.Builder
	expr.WriteByte('^')
	for rest := tpl; rest != ""; {
		i := strings.IndexAny(rest, "{}")
		if i < 0 {
			i = len(rest)
		}
		literal := rest[:i]
		if indexing {
			// An embedded variable (img-{id}) must stay at its parent.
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
			// The part before the first slash can be a variable's suffix.
			// Later complete segments and partial prefixes are all mandatory.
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
				variableDepth = true
			default:
				pattern = segmentExpression
			}
		}
		if name == "" || pattern == "" {
			return nil, fmt.Errorf("invalid route path %q: missing field or constraint", tpl)
		}
		if sep == ':' {
			// Validate each expression independently so unbalanced groups
			// cannot accidentally span two template variables.
			parsed, err := syntax.Parse(pattern, syntax.Perl)
			if err != nil {
				return nil, fmt.Errorf("invalid route path %q: %w", tpl, err)
			}
			if canMatchSlash(parsed) {
				variableDepth = true
				indexing = false
			}
		}
		if sep == '=' {
			variableDepth = true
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
			if variableDepth {
				boundary, err := regexp.Compile(expr.String() + "/$")
				if err != nil {
					return nil, err
				}
				route.boundary = boundary
			}
			if entry.handler == nil {
				parent, err := regexp.Compile(expr.String())
				if err != nil {
					return nil, err
				}
				route.parent = parent
			}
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
	route.re = re
	return route, nil
}

func (route *regexRoute) serveMatch(w http.ResponseWriter, r *http.Request, captures []string, scope *regexRoute) {
	vars := make(url.Values, len(route.fields))
	for i, name := range route.fields {
		// The prefix and child capture independently. Never replace a
		// parent PathValue when a child reuses the same field name.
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
