// Package legacymux exposes the legacy HTTP route template compiler.
package legacymux

import spinehttp "github.com/apus-run/spine/v3/transport/http"

type (
	Binding  = spinehttp.PathBinding
	Compiled = spinehttp.LegacyRoute
)

// Compile translates a legacy template into a ServeMux pattern and bindings.
func Compile(tpl string) (*Compiled, error) { return spinehttp.CompileLegacyRoute(tpl) }

// Handle registers a legacy template on r.
func Handle(r *spinehttp.Router, method, tpl string, h spinehttp.HandlerFunc, filters ...spinehttp.FilterFunc) {
	r.Handle(method, tpl, h, filters...)
}
