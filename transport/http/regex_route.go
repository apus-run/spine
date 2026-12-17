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
	root  *regexNode
	exact map[string]bool
}

type regexNode struct {
	literals map[string]*regexNode
	wildcard *regexNode
	routes   []*regexRoute
	first    int
	hasHead  bool
}

func (idx *regexIndex) add(route *regexRoute) {
	if idx.root == nil {
		idx.root = &regexNode{first: route.order}
		idx.exact = make(map[string]bool)
	}
	idx.exact[route.method+" "+route.template] = true
	node := idx.root
	node.hasHead = node.hasHead || route.method == http.MethodHead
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
	route.prefix = nil
	node.routes = append(node.routes, route)
}

// Regex templates operate on the decoded path. An encoded separator can
// reveal duplicate slashes or dot segments after net/http's escaped-path
// cleaning. Apply that redirect only to requests in the regex namespace.
func (idx *regexIndex) match(r *http.Request, best *routeMatch) string {
	decoded := r.URL.Path
	if r.Method != http.MethodConnect && r.URL.RawPath != "" && needsCanonicalPath(decoded) {
		clean := path.Clean(decoded)
		if clean != "/" && strings.HasSuffix(decoded, "/") {
			clean += "/"
		}
		idx.root.match(best, clean, clean, idx.exact)
		if best.regex == nil {
			return ""
		}
		return (&url.URL{Path: clean, RawQuery: r.URL.RawQuery}).String()
	}
	idx.root.match(best, decoded, decoded, idx.exact)
	return ""
}

func (node *regexNode) match(best *routeMatch, path, rest string, exact map[string]bool) {
	if best.precedes(node.first, best.method == http.MethodHead && node.hasHead) {
		return
	}
	for _, route := range node.routes {
		if best.method != http.MethodHead && best.entry != nil && best.entry.order < route.order {
			break
		}
		head := route.method == http.MethodHead
		if best.precedes(route.order, head) {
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
	method string
	re     *regexp.Regexp
	fields []string
	prefix []string // complete segments before the first unsupported constraint
	strict bool
	twin   string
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

func compilePathRegexp(method, tpl string, entry routeEntry, strict bool) (*regexRoute, error) {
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
				indexing = false
			}
			for part := range strings.SplitSeq(complete, "/") {
				if part != "" {
					route.prefix = append(route.prefix, part)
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
				indexing = false
			}
		}
		if sep == '=' {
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
	expr.WriteByte('$')
	re, err := regexp.Compile(expr.String())
	if err != nil {
		return nil, fmt.Errorf("invalid route path %q: %w", tpl, err)
	}
	if re.NumSubexp() != len(route.fields) {
		return nil, fmt.Errorf("invalid route path %q: use non-capturing groups (?:...) in constraints", tpl)
	}
	route.re = re
	return route, nil
}

func (route *regexRoute) serveMatch(w http.ResponseWriter, r *http.Request, captures []string) {
	vars := make(url.Values, len(route.fields))
	for i, name := range route.fields {
		vars.Set(name, captures[i+1])
		r.SetPathValue(name, captures[i+1])
	}
	r.Pattern = route.template
	if route.method != "" {
		r.Pattern = route.method + " " + r.Pattern
	}
	route.serve(w, r.WithContext(WithVars(r.Context(), vars)))
}
