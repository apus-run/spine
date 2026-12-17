package http

import (
	"net/http"
	"regexp"
	"strings"
)

// The parent publishes its own captures, even when a shorter branch
// ends inside a segment. Only that case needs a second, boundary-aware
// search to admit or reject the request.
func (route *regexRoute) matchPrefix(path string) ([]string, int) {
	captures := route.parent.FindStringSubmatch(path)
	if captures == nil {
		return nil, 0
	}
	n := len(captures[0])
	if n == len(path) || path[n] == '/' {
		return captures, n
	}
	end := route.re.FindStringIndex(path)
	if end == nil {
		return nil, 0
	}
	return captures, len(strings.TrimSuffix(path[:end[1]], "/"))
}

// Keep the parent's captures, as PathPrefix(...).Subrouter() does. The
// boundary used for child selection can differ from the parent's greedy
// match. Only the winning slot needs a scope-relative request for ServeMux.
func (s *Server) matchScopedNative(best *routeMatch, decoded, escaped string, scopeLen int) string {
	root := &s.native.root
	boundary := s.regexScope.boundary
	if boundary == nil {
		local := scopeSuffix(escaped, scopeLen)
		root.matchPath(best, local, endingFor(local))
		return local
	}

	// Multi-segment children use a joined expression. For fixed-depth
	// children each literal separator identifies exactly one possible
	// depth. A slash escaped inside a segment must not turn into a series
	// of progressively longer child parameters.
	var winner string
	end := endingFor(escaped)
	end.depth = 0
	if strings.HasSuffix(escaped, "/") {
		end.depth--
	}
	if scopeLen == len(decoded) {
		best.ending = routeEnding{}
		root.match(best, "", "")
	}
	encodedBoundary := false
	for i, j := len(escaped), len(decoded); i > 0 && j > 0; {
		next := i
		i--
		j--
		if i >= 2 && escaped[i-2] == '%' {
			i -= 2
		}
		if decoded[j] != '/' || j == 0 {
			continue
		}
		candidate := end
		candidate.depth++
		if escaped[i] == '/' {
			end.depth++
			encodedBoundary = false
		} else {
			// At most one alternate escaped delimiter per segment, plus
			// the boundary selected by the mount expression itself.
			if encodedBoundary && j != scopeLen {
				continue
			}
			encodedBoundary = true
			if candidate.depth == 1 {
				candidate.literal = decoded[j+1:]
			}
		}
		if !root.endings.accepts(candidate) {
			continue
		}
		local := escaped[i:]
		if escaped[i] == '%' {
			local = "/" + escaped[next:]
		}
		// A rejected boundary must not leak Allow, action eligibility or
		// pruning state into another candidate.
		trial := *best
		root.matchPath(&trial, local, candidate)
		if trial.entry == best.entry && len(trial.allow) == len(best.allow) && trial.actionMiss == best.actionMiss {
			continue
		}
		if j != scopeLen && !boundary.MatchString(decoded[:j+1]) {
			continue
		}
		if trial.entry != best.entry {
			winner = local
		}
		*best = trial
	}
	return winner
}

// scopeLen counts decoded bytes. Advance by whole escapes so %2F inside a
// child parameter is still a single ServeMux segment.
func scopeSuffix(escaped string, scopeLen int) string {
	for range scopeLen {
		if escaped[0] == '%' {
			escaped = escaped[3:]
		} else {
			escaped = escaped[1:]
		}
	}
	if strings.HasPrefix(escaped, "%") {
		return "/" + escaped[3:]
	}
	return escaped
}

func relativeRequest(r *http.Request, escaped string) *http.Request {
	u := *r.URL
	u.Path = unescapeSegment(escaped)
	u.RawPath = escaped
	req := r.WithContext(r.Context())
	req.URL = &u
	return req
}

// Join the mount and multi-segment child once at registration. RE2 then
// chooses the split using the original alternative and quantifier order.
// The final group includes the entire remainder, even repeated segments.
func compileScopedTail(scope *regexRoute, slot *routeSlot, order int) *regexRoute {
	route := &regexRoute{slot: slot, method: slot.method, routeEntry: routeEntry{order: order, template: slot.pattern}}
	path := strings.TrimPrefix(slot.pattern, slot.method+" ")
	var expr strings.Builder
	expr.WriteString(scope.parent.String())
	for part := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
		expr.WriteByte('/')
		switch {
		case part == "" || strings.HasSuffix(part, "...}"):
			expr.WriteString("((?s:.*))")
		case strings.HasPrefix(part, "{"):
			expr.WriteString("([^/]+)")
		default:
			literal := unescapeSegment(part)
			expr.WriteString(regexp.QuoteMeta(literal))
			if !strings.Contains(literal, "/") {
				route.anchors = append(route.anchors, anchorKey{text: literal})
			}
		}
	}
	expr.WriteByte('$')
	route.re = regexp.MustCompile(expr.String())
	return route
}

func (route *regexRoute) matchScopedTail(best *routeMatch, path string) {
	captures := route.re.FindStringSubmatch(path)
	redirect := captures == nil && !strings.HasSuffix(path, "/")
	if redirect {
		captures = route.re.FindStringSubmatch(path + "/")
	}
	if captures == nil {
		return
	}
	slot := route.slot
	previous := best.entry
	best.consider([]*routeSlot{slot}, captures[len(captures)-1], redirect)
	if best.entry != previous {
		best.regex = route
		best.captures = captures[len(captures)-len(slot.wildcardNames):]
	}
}
