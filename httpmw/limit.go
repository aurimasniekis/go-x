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
// A limit cannot be raised further in: to give some requests of one chain
// another limit, use [LimitBodyFunc] instead. It
// panics if n is not positive (a zero limit is a configuration mistake, not
// "unlimited"). The returned middleware is safe for concurrent use.
func LimitBody(n int64, onError ErrorFunc) func(http.Handler) http.Handler {
	if n <= 0 {
		panic(fmt.Sprintf("httpmw: LimitBody limit must be positive, got %d", n))
	}
	return limitBody(func(*http.Request) int64 { return n }, onError)
}

// LimitBodyFunc is [LimitBody] with the limit chosen for each request: one
// chain can then give an upload route a larger limit than every other route,
// which a second LimitBody further in cannot do (the outer limit still
// applies).
//
// limit returns the maximum body size in bytes for a request. A result of
// zero or less means n, the default, never "unlimited", so a route that
// limit does not know stays capped; return [math.MaxInt64] to lift the cap.
// limit is called once per request, before the next handler and before any
// routing further in, so match on r.Method and r.URL.Path: r.Pattern is not
// set yet unless an outer [http.ServeMux] matched.
//
// Refusing and reading work as in LimitBody, with the request's own limit.
// It panics if n is not positive or limit is nil. The returned middleware is
// safe for concurrent use, provided limit and onError are.
func LimitBodyFunc(n int64, limit func(*http.Request) int64, onError ErrorFunc) func(http.Handler) http.Handler {
	if n <= 0 {
		panic(fmt.Sprintf("httpmw: LimitBodyFunc default limit must be positive, got %d", n))
	}
	if limit == nil {
		panic("httpmw: LimitBodyFunc needs a limit function")
	}
	return limitBody(func(r *http.Request) int64 {
		if m := limit(r); m > 0 {
			return m
		}
		return n
	}, onError)
}

// limitBody caps each request body at limit(r), which must be positive.
func limitBody(limit func(*http.Request) int64, onError ErrorFunc) func(http.Handler) http.Handler {
	if onError == nil {
		onError = Problem
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := limit(r)
			if r.ContentLength > n {
				onError(w, r, http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = http.MaxBytesReader(innermost(w), r.Body, n)
			next.ServeHTTP(w, r)
		})
	}
}
