package httpmw

import (
	"net/http"
	"slices"
)

// Chain composes middleware into one. The first middleware is the outermost:
// Chain(a, b, c)(h) is a(b(c(h))), so a request passes through a, then b,
// then c, then h. Chain with no middleware returns the handler unchanged.
func Chain(mws ...func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	mws = slices.Clone(mws)
	return func(h http.Handler) http.Handler {
		for _, mw := range slices.Backward(mws) {
			h = mw(h)
		}
		return h
	}
}
