package httpmw

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
)

// Recover returns middleware that turns a panic in the next handler into a
// 500 response written by onError ([Problem] when nil) and, when log is not
// nil, one error record "http panic" with the panic value, the stack, the
// method, the path and the request ID. The panic value and stack never reach
// the client.
//
// A panic with [http.ErrAbortHandler] is passed on untouched: it is how a
// handler aborts a response on purpose. When the response had already
// started (a status or body was sent) or the connection was hijacked, nothing
// more can be written; Recover logs the panic and then panics with
// http.ErrAbortHandler, so the server drops the connection and the client
// does not take a truncated response for a complete one.
//
// Before onError runs, Recover removes the headers that describe the
// half-built response (Content-Type, Content-Encoding, Content-Length,
// ETag, Set-Cookie and similar), so the 500 body decodes and no cookie from
// the failed handler leaks. Other headers, such as those set by outer
// middleware, are kept.
//
// Place Recover inside [AccessLog] and [SecurityHeaders], so the 500 is
// logged and carries the security headers. The returned middleware is safe
// for concurrent use.
func Recover(log *slog.Logger, onError ErrorFunc) func(http.Handler) http.Handler {
	if onError == nil {
		onError = Problem
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sw := NewStatusWriter(w)
			defer func(ctx context.Context) {
				v := recover()
				if v == nil {
					return
				}
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(v)
				}
				if log != nil {
					attrs := []slog.Attr{
						slog.String("panic", fmt.Sprint(v)),
						slog.String("stack", string(debug.Stack())),
						slog.String("method", r.Method),
						slog.String("path", r.URL.Path),
					}
					if id := RequestIDFrom(ctx); id != "" {
						attrs = append(attrs, slog.String("request_id", id))
					}
					log.LogAttrs(ctx, slog.LevelError, "http panic", attrs...)
				}
				if sw.Status() != 0 || sw.Hijacked() {
					panic(http.ErrAbortHandler)
				}
				clearResponseHeaders(w.Header())
				onError(sw, r, http.StatusInternalServerError)
			}(r.Context())
			next.ServeHTTP(sw, r)
		})
	}
}

// clearResponseHeaders removes the headers that describe a half-built
// response's body, or carry state from the failed request.
func clearResponseHeaders(h http.Header) {
	for _, k := range []string{
		"Content-Encoding", "Content-Length", "Content-Type", "Content-Range",
		"Content-Language", "Content-Location", "Content-Disposition", "Content-MD5",
		"Digest", "Accept-Ranges", "ETag", "Last-Modified", "Set-Cookie", "Trailer",
	} {
		h.Del(k)
	}
}
