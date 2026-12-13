package metrics

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Unmatched is the route label of a request no route matched: the route
// function returned "" (for [http.ServeMux], a 404 or a redirect it
// answered itself).
const Unmatched = "unmatched"

// HTTPMiddleware wraps next and records, for every request:
//
//   - http_requests_total{route,method,code}: a counter; code is the
//     status class ("2xx", "4xx", ...);
//   - http_request_duration_seconds{route,method}: a histogram of the time
//     until next returned;
//   - http_requests_in_flight: a gauge of the requests being served.
//
// route is the matched route template, read after next has returned (see
// [WithRoute]; the default is the path part of [http.Request.Pattern]),
// [Unmatched] when nothing matched, and [Other] once [WithRouteLimit]
// distinct routes have been seen. method is the request method when it is
// one of the nine standard methods, [Other] otherwise. Raw paths, query
// strings and client addresses never become labels.
//
// A request whose handler panics before writing a status is counted as
// 5xx; the panic continues up the stack. A handler that writes nothing is
// counted as 2xx, as net/http answers 200. A hijacked connection (for
// example a WebSocket upgrade) is counted as 1xx.
//
// [http.ServeMux] sets the pattern on the request it receives, so wrap the
// mux itself: put middleware that replaces the request (r.WithContext)
// outside this one, or every request is counted as [Unmatched]. The
// response writer passed to next supports [http.Flusher], [http.Hijacker]
// and [http.NewResponseController].
func (m *Metrics) HTTPMiddleware(next http.Handler) http.Handler {
	if m == nil {
		return next
	}
	inFlight := m.httpInFlight.WithLabelValues()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := m.cfg.now()
		inFlight.Inc()
		sw := &statusWriter{ResponseWriter: w}
		returned := false
		defer func() {
			inFlight.Dec()
			status := sw.status
			switch {
			case status != 0:
			case returned:
				status = http.StatusOK
			default:
				status = http.StatusInternalServerError
			}
			m.observeHTTP(m.route(r), r.Method, status, m.cfg.now().Sub(start))
		}()
		next.ServeHTTP(sw, r)
		returned = true
	})
}

func (m *Metrics) observeHTTP(route, method string, status int, d time.Duration) {
	meth := methodLabel(method)
	m.httpRequests.WithLabelValues(route, meth, codeClass(status)).Inc()
	m.httpDuration.WithLabelValues(route, meth).Observe(d.Seconds())
}

// route returns the bounded route label of r.
func (m *Metrics) route(r *http.Request) string {
	var route string
	if m.cfg.route != nil {
		route = m.cfg.route(r)
	} else {
		route = patternRoute(r.Pattern)
	}
	if route == "" {
		return Unmatched
	}
	return m.routes.Value(route)
}

// patternRoute returns the path part of an http.ServeMux pattern
// ("[METHOD ][HOST]/[PATH]"), or "" when the pattern has none.
func patternRoute(p string) string {
	if i := strings.IndexAny(p, " \t"); i >= 0 {
		p = strings.TrimLeft(p[i:], " \t")
	}
	i := strings.IndexByte(p, '/')
	if i < 0 {
		return ""
	}
	return p[i:]
}

// methodLabel returns method when it is a standard HTTP method, and Other
// otherwise.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	default:
		return Other
	}
}

// codeClass returns the status class of code ("2xx"), or Other for a code
// outside 100-599.
func codeClass(code int) string {
	switch code / 100 {
	case 1:
		return "1xx"
	case 2:
		return "2xx"
	case 3:
		return "3xx"
	case 4:
		return "4xx"
	case 5:
		return "5xx"
	default:
		return Other
	}
}

// statusWriter records the final status a handler sends.
type statusWriter struct {
	http.ResponseWriter
	status int
}

// WriteHeader records the first final status and forwards code.
func (w *statusWriter) WriteHeader(code int) {
	// Informational responses other than 101 precede the final one.
	if w.status == 0 && (code >= 200 || code == http.StatusSwitchingProtocols || code < 100) {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write records an implicit 200 when no status was sent and forwards p.
func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	// The error is returned as is: callers compare it with io.ErrShortWrite,
	// syscall errors and the like, and a wrapper would only hide its source.
	return w.ResponseWriter.Write(p) //nolint:wrapcheck // pass-through of the underlying writer's error
}

// ReadFrom copies r to the underlying writer, using its [io.ReaderFrom]
// (the sendfile fast path of net/http) when it has one, and records an
// implicit 200 when no status was sent.
func (w *statusWriter) ReadFrom(r io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(r) //nolint:wrapcheck // pass-through of the underlying writer's error
	}
	// Hide this method so io.Copy does not call it again.
	return io.Copy(struct{ io.Writer }{w.ResponseWriter}, r) //nolint:wrapcheck // pass-through
}

// Flush sends buffered data to the client, when the underlying writer
// supports it.
func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Hijack takes over the connection, when the underlying writer supports
// it; it returns an error wrapping [http.ErrNotSupported] otherwise.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, fmt.Errorf("metrics: hijack: %w", err)
	}
	if w.status == 0 {
		w.status = http.StatusSwitchingProtocols
	}
	return conn, rw, nil
}

// Unwrap returns the underlying writer, for [http.NewResponseController].
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
