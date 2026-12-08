package http

import (
	"fmt"
	"go/token"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

type validator struct {
	wildcard string
	re       *regexp.Regexp
}

// LegacyRoute is a compiled Gorilla or google.api.http route template.
type LegacyRoute struct {
	Pattern    string
	Action     string
	Bindings   []PathBinding
	validators []validator
}

func legacyPrepare(cr *LegacyRoute) func(*http.Request) (*http.Request, bool) {
	if len(cr.validators) == 0 && len(cr.Bindings) == 0 {
		return nil
	}
	return func(r *http.Request) (*http.Request, bool) {
		for _, v := range cr.validators {
			if !v.re.MatchString(r.PathValue(v.wildcard)) {
				return nil, false
			}
		}
		if len(cr.Bindings) > 0 {
			vars := make(url.Values, len(cr.Bindings))
			for _, b := range cr.Bindings {
				vars.Set(b.Field, b.Value(r))
			}
			for field, values := range vars {
				r.SetPathValue(field, values[0])
			}
			r = r.WithContext(WithVars(r.Context(), vars))
		}
		return r, true
	}
}

// CompileLegacyRoute translates a legacy template into a native ServeMux pattern.
func CompileLegacyRoute(tpl string) (*LegacyRoute, error) {
	if tpl == "" {
		return nil, fmt.Errorf("invalid route path %q: empty", tpl)
	}
	cr := &LegacyRoute{}
	rest := tpl
	if i := strings.LastIndex(rest, "}"); i >= 0 {
		tail := rest[i+1:]
		if strings.HasPrefix(tail, ":") && isIdent(tail[1:], false) {
			cr.Action = tail[1:]
			rest = rest[:i+1]
		}
	}

	reserved := make(map[string]bool)
	for offset := 0; offset < len(rest); {
		start := strings.IndexByte(rest[offset:], '{')
		if start < 0 {
			break
		}
		start += offset
		end := varEnd(rest[start:])
		if end < 0 {
			break
		}
		field, _, _ := cutVar(rest[start+1 : start+end])
		field = strings.TrimSuffix(field, "...")
		if isIdent(field, true) {
			reserved[field] = true
		}
		offset = start + end + 1
	}

	var (
		out       strings.Builder
		used      = map[string]bool{}
		nextSynth int
	)
	newWildcard := func(field string) string {
		base := field
		if !isIdent(base, true) {
			for {
				base = fmt.Sprintf("p%d", nextSynth)
				nextSynth++
				if !reserved[base] && !used[base] {
					break
				}
			}
		}
		n := base
		for suffix := 1; used[n] || (n != base && reserved[n]); suffix++ {
			n = fmt.Sprintf("%s%d", base, suffix)
		}
		used[n] = true
		return n
	}

	for i := 0; i < len(rest); {
		c := rest[i]
		if c != '{' {
			if c == '}' {
				return nil, fmt.Errorf("invalid route path %q: unexpected '}'", tpl)
			}
			out.WriteByte(c)
			i++
			continue
		}
		end := varEnd(rest[i:])
		if end < 0 {
			return nil, fmt.Errorf("invalid route path %q: unclosed '{'", tpl)
		}
		atEnd := i+end+1 == len(rest)
		field, constraint, sep := cutVar(rest[i+1 : i+end])
		if field == "" {
			return nil, fmt.Errorf("invalid route path %q: empty variable name", tpl)
		}
		if sep == 0 && field == "$" {
			out.WriteString("{$}")
			i += end + 1
			continue
		}
		multi := sep == 0 && strings.HasSuffix(field, "...")
		if multi {
			if !atEnd {
				return nil, fmt.Errorf("invalid route path %q: multi-segment wildcard %q must be last", tpl, field)
			}
			field = strings.TrimSuffix(field, "...")
		}
		b := PathBinding{Field: field}
		switch {
		case multi:
			name := newWildcard(field)
			out.WriteString("{" + name + "...}")
			b.Segments, b.Wildcards = []string{"**"}, []string{name}
		case sep == 0:
			name := newWildcard(field)
			out.WriteString("{" + name + "}")
			b.Segments, b.Wildcards = []string{"*"}, []string{name}
		default:
			segs, kinds, err := parseConstraint(constraint, sep, tpl)
			if err != nil {
				return nil, err
			}
			for si, seg := range segs {
				if si > 0 {
					out.WriteByte('/')
				}
				switch kinds[si] {
				case segLiteral:
					lit := seg
					if sep == ':' {
						lit = unquoteMeta(seg)
					}
					out.WriteString(lit)
					b.Segments = append(b.Segments, lit)
				case segSingle:
					name := newWildcard(field)
					out.WriteString("{" + name + "}")
					b.Segments = append(b.Segments, "*")
					b.Wildcards = append(b.Wildcards, name)
					if seg != "*" && seg != "[^/]+" {
						re, err := regexp.Compile("^(?:" + seg + ")$")
						if err != nil {
							return nil, fmt.Errorf("invalid route path %q: bad constraint %q: %w", tpl, seg, err)
						}
						cr.validators = append(cr.validators, validator{wildcard: name, re: re})
					}
				case segMulti:
					if !atEnd {
						return nil, fmt.Errorf("invalid route path %q: %q must be the last segment", tpl, seg)
					}
					name := newWildcard(field)
					out.WriteString("{" + name + "...}")
					b.Segments = append(b.Segments, "**")
					b.Wildcards = append(b.Wildcards, name)
				}
			}
		}
		cr.Bindings = append(cr.Bindings, b)
		i += end + 1
	}

	cr.Pattern = out.String()
	if cr.Action != "" && (!strings.HasSuffix(cr.Pattern, "}") || strings.HasSuffix(cr.Pattern, "{$}")) {
		cr.Pattern += ":" + cr.Action
		cr.Action = ""
	}
	return cr, nil
}

type segKind int

const (
	segLiteral segKind = iota
	segSingle
	segMulti
)

func varEnd(s string) int {
	depth, inClass := 0, false
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if inClass {
			if s[i] == ']' {
				inClass = false
			}
			continue
		}
		switch s[i] {
		case '[':
			inClass = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func cutVar(body string) (string, string, byte) {
	i := strings.IndexAny(body, "=:")
	if i < 0 {
		return body, "", 0
	}
	return body[:i], body[i+1:], body[i]
}

func parseConstraint(constraint string, sep byte, tpl string) ([]string, []segKind, error) {
	if constraint == "" {
		return nil, nil, fmt.Errorf("invalid route path %q: empty constraint", tpl)
	}
	raw := splitConstraint(constraint)
	segs := make([]string, len(raw))
	kinds := make([]segKind, len(raw))
	for i, seg := range raw {
		if seg == "" {
			return nil, nil, fmt.Errorf("invalid route path %q: empty segment in %q", tpl, constraint)
		}
		if sep == '=' {
			switch seg {
			case "*":
				segs[i], kinds[i] = seg, segSingle
			case "**":
				if i != len(raw)-1 {
					return nil, nil, fmt.Errorf("invalid route path %q: %q must be the last segment", tpl, seg)
				}
				segs[i], kinds[i] = seg, segMulti
			default:
				segs[i], kinds[i] = seg, segLiteral
			}
			continue
		}
		switch {
		case seg == "[^/]+":
			segs[i], kinds[i] = seg, segSingle
		case seg == ".*":
			if i != len(raw)-1 {
				return nil, nil, fmt.Errorf("invalid route path %q: %q must be the last segment", tpl, seg)
			}
			segs[i], kinds[i] = seg, segMulti
		case isResidualRegex(seg):
			segs[i], kinds[i] = seg, segSingle
		default:
			segs[i], kinds[i] = seg, segLiteral
		}
	}
	return segs, kinds, nil
}

func splitConstraint(c string) []string {
	var segs []string
	i := 0
	for {
		if strings.HasPrefix(c[i:], "[^/]+") && (i+5 == len(c) || c[i+5] == '/') {
			segs = append(segs, "[^/]+")
			if i+5 == len(c) {
				break
			}
			i += 6
			continue
		}
		j, inClass := i, false
		for j < len(c) {
			if c[j] == '\\' && j+1 < len(c) {
				j += 2
				continue
			}
			switch c[j] {
			case '[':
				inClass = true
			case ']':
				inClass = false
			case '/':
				if !inClass {
					goto done
				}
			}
			j++
		}
	done:
		segs = append(segs, c[i:j])
		if j == len(c) {
			break
		}
		i = j + 1
	}
	return segs
}

func isResidualRegex(seg string) bool {
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if c == '\\' {
			if i+1 < len(seg) && strings.IndexByte(`\.+*?()|[]{}^$`, seg[i+1]) >= 0 {
				i++
				continue
			}
			return true
		}
		if strings.IndexByte(`.*+?()|[]{}^$`, c) >= 0 {
			return true
		}
	}
	return false
}

func unquoteMeta(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && strings.IndexByte(`\.+*?()|[]{}^$`, s[i+1]) >= 0 {
			b.WriteByte(s[i+1])
			i++
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isIdent(s string, noLeadingDigit bool) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '_', 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
		case (!noLeadingDigit || i > 0) && '0' <= c && c <= '9':
		default:
			return false
		}
	}
	return true
}

// Native wildcards occupy an entire segment. Historical generators also
// emitted dotted fields, regex constraints and suffix verbs in that position.
func needsLegacyRoute(p string) bool {
	seen := make(map[string]bool)
	for {
		_, rest, found := strings.Cut(p, "{")
		if !found {
			return false
		}
		field, tail, closed := strings.Cut(rest, "}")
		if !closed {
			return true
		}
		if tail != "" && tail[0] != '/' {
			return true
		}
		name := strings.TrimSuffix(field, "...")
		if seen[name] || (name != "$" && !token.IsIdentifier(name) && !token.IsKeyword(name)) {
			return true
		}
		seen[name] = true
		p = tail
	}
}
