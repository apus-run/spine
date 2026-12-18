package http

import (
	"math"
	"slices"
	"strings"
)

// A variable that consumes slashes makes the offset of the next literal
// unknown. Index that literal at segment boundaries, leaving the full RE2
// expression responsible for ordering, validation and captures.
type regexAnchor struct {
	next           map[byte]*regexAnchor
	whole, partial []*regexRoute
	namespace      bool
}

type anchorKey struct {
	text    string
	partial bool
}

// Choose one necessary literal with the fewest candidates. A common
// "resources" or "books-" prefix can then give way to a later resource
// name. Existing buckets stay in registration order.
func (a *regexAnchor) add(route *regexRoute) {
	key := route.anchors[0]
	size := math.MaxInt
	for _, candidate := range route.anchors {
		n := a
		for i := 0; n != nil && i < len(candidate.text); i++ {
			n = n.next[candidate.text[i]]
		}
		if n == nil {
			key = candidate
			break
		}
		count := len(n.whole)
		if candidate.partial {
			count = len(n.partial)
		}
		if count < size {
			key, size = candidate, count
		}
		if size == 0 {
			break
		}
	}
	a = a.insert(key.text)
	if key.partial {
		a.partial = append(a.partial, route)
	} else {
		a.whole = append(a.whole, route)
	}
}

func (a *regexAnchor) insert(text string) *regexAnchor {
	for i := 0; i < len(text); i++ {
		b := text[i]
		if a.next == nil {
			a.next = make(map[byte]*regexAnchor)
		}
		if a.next[b] == nil {
			a.next[b] = new(regexAnchor)
		}
		a = a.next[b]
	}
	return a
}

func (a *regexAnchor) match(best *regexMatch, path, rest string, exact map[string]bool) {
	// Evaluate each bucket at most once on paths with repeated segments.
	// Several anchors can occur on the same path. Keep the common case
	// on the stack and bound the linear search for long paths.
	var local [4]*regexRoute
	used := local[:0]
	var overflow map[*regexRoute]bool
	try := func(routes []*regexRoute) {
		if len(routes) == 0 {
			return
		}
		key := routes[0]
		if slices.Contains(used, key) || overflow[key] {
			return
		}
		if len(used) < cap(used) {
			used = append(used, key)
		} else {
			if overflow == nil {
				overflow = make(map[*regexRoute]bool)
			}
			overflow[key] = true
		}
		best.matchRegex(routes, path, exact)
	}
	for segment := range strings.SplitSeq(rest, "/") {
		n := a
		for i := 0; i < len(segment); i++ {
			n = n.next[segment[i]]
			if n == nil {
				break
			}
			try(n.partial)
		}
		if n != nil {
			try(n.whole)
		}
	}
}
