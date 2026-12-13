package httpmw

import (
	"fmt"
	"net/http"
)

// innermost follows Unwrap through wrappers such as [StatusWriter], so
// [http.MaxBytesReader] sees the server's own writer and can ask it to close
// the connection.
func innermost(w http.ResponseWriter) http.ResponseWriter {
	for {
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}
		w = u.Unwrap()
	}
}

// LimitBody returns middleware that caps request bodies at n bytes. A request
// whose Content-Length is larger is refused at once with 413 written by
// onError ([Problem] when nil), before the next handler runs. Otherwise the
// body is wrapped with [http.MaxBytesReader]: reading past n bytes fails with
// an [*http.MaxBytesError], which the handler should answer with 413
// (errors.As finds it), and the server closes the connection after the
// response. This also holds behind [AccessLog] and [Recover]: the limit is
// applied to the innermost writer that [http.ResponseController] can reach.
//
// Apply a larger limit to upload routes by wrapping them separately. It
// panics if n is not positive (a zero limit is a configuration mistake, not
// "unlimited"). The returned middleware is safe for concurrent use.
func LimitBody(n int64, onError ErrorFunc) func(http.Handler) http.Handler {
	if n <= 0 {
		panic(fmt.Sprintf("httpmw: LimitBody limit must be positive, got %d", n))
	}
	if onError == nil {
		onError = Problem
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength > n {
				onError(w, r, http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = http.MaxBytesReader(innermost(w), r.Body, n)
			next.ServeHTTP(w, r)
		})
	}
}
