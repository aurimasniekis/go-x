package httpmw

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// DefaultWriteIdle is how long [WriteProgress] gives each piece of a
	// response to reach the client when [WithWriteIdle] is not used.
	DefaultWriteIdle = 30 * time.Second

	// DefaultWriteChunk is the most bytes [WriteProgress] writes under one
	// deadline when [WithWriteChunk] is not used (32 KiB).
	DefaultWriteChunk = 32 << 10
)

// WriteProgressOption configures [WriteProgress].
type WriteProgressOption func(*writeProgress)

type writeProgress struct {
	idle    time.Duration
	chunk   int
	now     func() time.Time
	wsPaths []string
}

// WithWriteIdle sets how long each write (of at most the chunk size) may take
// to reach the client. Zero or negative disables the guard: [WriteProgress]
// then returns the handler unchanged. The default is [DefaultWriteIdle].
func WithWriteIdle(d time.Duration) WriteProgressOption {
	return func(c *writeProgress) { c.idle = d }
}

// WithWriteChunk sets the most bytes written under one deadline. Values below
// one are ignored. The default is [DefaultWriteChunk]. A smaller chunk cuts a
// stalled client sooner after a large write; a larger one costs fewer
// deadline updates.
func WithWriteChunk(n int) WriteProgressOption {
	return func(c *writeProgress) {
		if n > 0 {
			c.chunk = n
		}
	}
}

// WithWriteClock sets the function that supplies "now" for write deadlines.
// A nil function is ignored. The default is [time.Now].
func WithWriteClock(now func() time.Time) WriteProgressOption {
	return func(c *writeProgress) {
		if now != nil {
			c.now = now
		}
	}
}

// WithWriteWebSocketPaths exempts real WebSocket opening handshakes on the
// given URL paths from [WriteProgress]. Without it nothing is exempt: a
// client can add the upgrade headers to any GET, so a default exemption
// would let it switch the guard off on a download. Handlers that hijack the
// connection do not need the exemption for the guard to get out of their way
// (Hijack clears the deadline); it only keeps the handshake itself unguarded.
func WithWriteWebSocketPaths(paths ...string) WriteProgressOption {
	return func(c *writeProgress) { c.wsPaths = slices.Clone(paths) }
}

// WriteProgress returns middleware that gives every response write an idle
// deadline, so a client that stops reading is cut off while a slow one that
// keeps reading is not.
//
// The response is written in pieces of at most the chunk size
// ([WithWriteChunk]); before each piece, and before each Flush, the write
// deadline of the connection is set to now plus the idle time
// ([WithWriteIdle]). A write that cannot reach the client in that time fails
// with a timeout error, the handler ends and the server closes the
// connection instead of holding the response in memory. The bound is on
// progress, not on total time: a long download or event stream that keeps
// moving is never cut off. Once the handler returns, the data net/http still
// has buffered gets one more idle period.
//
// A deadline left on the connection by an earlier request is cleared before
// the handler runs. The guard needs a server connection that supports write
// deadlines (net/http's HTTP/1 and HTTP/2 servers do); on a writer that does
// not, such as [net/http/httptest.ResponseRecorder], it does nothing.
//
// A handler that hijacks the connection (WebSocket, raw TCP) is released:
// Hijack clears the write deadline and the guard sets none afterwards. List
// routes with [WithWriteWebSocketPaths] to pass their real WebSocket
// handshakes (a body-less HTTP/1.1 GET with Connection: upgrade and
// Upgrade: websocket) through untouched; with no paths nothing is exempt.
//
// WriteProgress replaces the server's WriteTimeout for the request: it
// clears the write deadline that WriteTimeout set, so the total time of a
// response is bounded only by progress.
//
// The writer the handler receives forwards Flush and Hijack and unwraps for
// [http.ResponseController]. Hijack clears the write deadline before handing
// the connection over. Deadlines the handler sets itself through
// [http.ResponseController.SetWriteDeadline] are replaced by the next write.
// The returned middleware is safe for concurrent use; the writer belongs to
// one request.
func WriteProgress(opts ...WriteProgressOption) func(http.Handler) http.Handler {
	cfg := writeProgress{idle: DefaultWriteIdle, chunk: DefaultWriteChunk, now: time.Now}
	for _, o := range opts {
		o(&cfg)
	}
	return func(next http.Handler) http.Handler {
		if cfg.idle <= 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if websocketHandshake(r) && slices.Contains(cfg.wsPaths, r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			rc := http.NewResponseController(w)
			// A deadline the previous response on this keep-alive connection
			// left behind must not cut this one short.
			_ = rc.SetWriteDeadline(time.Time{})
			pw := &progressWriter{ResponseWriter: w, rc: rc, cfg: &cfg}
			next.ServeHTTP(pw, r)
			if pw.hijacked.Load() {
				// The connection is the handler's now; a deadline would cut
				// its later writes.
				return
			}
			// net/http flushes the rest of the response after the handler
			// returns: that, too, must make progress.
			_ = rc.SetWriteDeadline(cfg.now().Add(cfg.idle))
		})
	}
}

// websocketHandshake reports whether r is a real WebSocket opening handshake:
// a body-less HTTP/1.1 GET with the upgrade headers (RFC 6455 section 4.1).
// The headers alone are not enough: any client can add them to a POST.
func websocketHandshake(r *http.Request) bool {
	return r.Method == http.MethodGet && r.ProtoMajor == 1 && r.ProtoMinor >= 1 &&
		(r.Body == nil || r.Body == http.NoBody) && r.ContentLength <= 0 && len(r.TransferEncoding) == 0 &&
		hasToken(r.Header.Values("Connection"), "upgrade") && hasToken(r.Header.Values("Upgrade"), "websocket")
}

// hasToken reports whether any value of a comma-separated header lists token,
// ignoring case.
func hasToken(values []string, token string) bool {
	for _, v := range values {
		for t := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

type progressWriter struct {
	http.ResponseWriter

	rc  *http.ResponseController
	cfg *writeProgress

	hijacked atomic.Bool
}

func (w *progressWriter) arm() {
	_ = w.rc.SetWriteDeadline(w.cfg.now().Add(w.cfg.idle))
}

// Write writes p in pieces of at most the chunk size, each under a fresh
// deadline.
func (w *progressWriter) Write(p []byte) (int, error) {
	n := 0
	for {
		c := min(len(p), w.cfg.chunk)
		w.arm()
		m, err := w.ResponseWriter.Write(p[:c])
		n += m
		if err != nil {
			return n, err //nolint:wrapcheck // a ResponseWriter's errors pass through unchanged
		}
		p = p[c:]
		if len(p) == 0 {
			return n, nil
		}
	}
}

// Flush flushes under the same deadline (event streams flush after every
// event).
func (w *progressWriter) Flush() { _ = w.FlushError() }

// FlushError is Flush that reports failure; [http.ResponseController] prefers
// it.
func (w *progressWriter) FlushError() error {
	w.arm()
	if err := w.rc.Flush(); err != nil {
		return fmt.Errorf("httpmw: flush: %w", err)
	}
	return nil
}

// Hijack clears the write deadline and takes over the connection.
func (w *progressWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	_ = w.rc.SetWriteDeadline(time.Time{})
	conn, rw, err := w.rc.Hijack()
	if err != nil {
		return nil, nil, fmt.Errorf("httpmw: hijack: %w", err)
	}
	w.hijacked.Store(true)
	return conn, rw, nil
}

// Unwrap returns the wrapped writer, for [http.ResponseController].
func (w *progressWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
