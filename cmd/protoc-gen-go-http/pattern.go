package main

import (
	"fmt"
	"os"
	"strings"
)

type compiledVar struct {
	Field     string   // business field path ("id", "name", "book.name")
	Segments  []string // value segments: literals, "*" and "**"
	Wildcards []string // ServeMux wildcard names for the "*" / "**" segments
}

type compiledPattern struct {
	Path     string        // ServeMux pattern path
	Template string        // original template (kept for metadata)
	Vars     []compiledVar // one per template variable
	Action   string        // trailing custom-verb suffix ("" when absent)
}

func compilePattern(tpl string) (*compiledPattern, error) {
	if strings.HasSuffix(tpl, "/") {
		fmt.Fprintf(os.Stderr, "\u001B[33mWARN\u001B[m: Path %s should not end with \"/\" \n", tpl)
	}
	cp := &compiledPattern{Template: tpl}

	rest := tpl
	if i := strings.LastIndex(rest, "}"); i >= 0 {
		tail := rest[i+1:]
		if strings.HasPrefix(tail, ":") && isVerb(tail[1:]) {
			cp.Action = tail[1:]
			rest = rest[:i+1]
		}
	}

	// Reserve native single-segment Go-identifier variable names first so synthetic
	// pN names never collide with them.
	reserved := make(map[string]bool)
	for offset := 0; offset < len(rest); {
		start := strings.IndexByte(rest[offset:], '{')
		if start < 0 {
			break
		}
		start += offset
		end := strings.IndexByte(rest[start:], '}')
		if end < 0 {
			break
		}
		body := rest[start+1 : start+end]
		if !strings.ContainsRune(body, '=') && isGoIdent(body) {
			reserved[body] = true
		}
		offset = start + end + 1
	}

	used := make(map[string]bool)
	wc := 0
	nextSynthetic := func() string {
		for {
			name := fmt.Sprintf("p%d", wc)
			wc++
			if !reserved[name] && !used[name] {
				used[name] = true
				return name
			}
		}
	}

	var path strings.Builder
	for i := 0; i < len(rest); {
		c := rest[i]
		if c != '{' {
			if c == '}' {
				return nil, fmt.Errorf("invalid path template %q: unexpected '}'", tpl)
			}
			path.WriteByte(c)
			i++
			continue
		}
		end := strings.IndexByte(rest[i:], '}')
		if end < 0 {
			return nil, fmt.Errorf("invalid path template %q: unclosed '{'", tpl)
		}
		atEnd := i+end+1 == len(rest)
		body := rest[i+1 : i+end]
		field, constraint := body, ""
		if j := strings.IndexByte(body, '='); j >= 0 {
			field, constraint = body[:j], body[j+1:]
		}
		if field == "" {
			return nil, fmt.Errorf("invalid path template %q: empty variable name", tpl)
		}
		v := compiledVar{Field: field}
		if constraint == "" {
			name := ""
			if isGoIdent(field) && !used[field] {
				name = field
				used[name] = true
			} else {
				name = nextSynthetic()
			}
			path.WriteString("{" + name + "}")
			v.Segments = []string{"*"}
			v.Wildcards = []string{name}
		} else {
			segs := strings.Split(constraint, "/")
			for si, seg := range segs {
				if si > 0 {
					path.WriteByte('/')
				}
				switch seg {
				case "*":
					name := nextSynthetic()
					path.WriteString("{" + name + "}")
					v.Segments = append(v.Segments, "*")
					v.Wildcards = append(v.Wildcards, name)
				case "**":
					if si != len(segs)-1 || !atEnd {
						return nil, fmt.Errorf("invalid path template %q: '**' must be the last segment", tpl)
					}
					name := nextSynthetic()
					path.WriteString("{" + name + "...}")
					v.Segments = append(v.Segments, "**")
					v.Wildcards = append(v.Wildcards, name)
				default:
					if seg == "" {
						return nil, fmt.Errorf("invalid path template %q: empty segment in %q", tpl, constraint)
					}
					if strings.ContainsAny(seg, "{}") {
						return nil, fmt.Errorf("invalid path template %q: literal segment %q must not contain '{{' or '}}'", tpl, seg)
					}
					path.WriteString(seg)
					v.Segments = append(v.Segments, seg)
				}
			}
		}
		cp.Vars = append(cp.Vars, v)
		i += end + 1
	}
	cp.Path = path.String()
	if cp.Action != "" && (!strings.HasSuffix(cp.Path, "}") || strings.HasSuffix(cp.Path, "{$}")) {
		cp.Path += ":" + cp.Action
		cp.Action = ""
	}
	if strings.HasSuffix(cp.Path, "/") {
		cp.Path += "{$}"
	}
	return cp, nil
}

func isGoIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '_', 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
		case i > 0 && '0' <= c && c <= '9':
		default:
			return false
		}
	}
	return true
}

func isVerb(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '_', 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		default:
			return false
		}
	}
	return true
}
