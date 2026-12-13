package httpmw

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultReadIdle is how long [ReadProgress] waits for each read of a request
// body to bring data when [WithReadIdle] is not used.
const DefaultReadIdle = 30 * time.Second

// ReadProgressOption configures [ReadProgress].
type ReadProgressOption func(*readProgress)

type readProgress struct {
	idle  time.Duration
	bound time.Duration
	now   func() time.Time
}

// WithReadIdle sets how long each read of the request body may wait for data.
// Zero or negative disables the guard: [ReadProgress] then returns the
// handler unchanged. The default is [DefaultReadIdle].
func WithReadIdle(d time.Duration) ReadProgressOption {
	return func(c *readProgress) { c.idle = d }
}

// WithBodyBound sets a total time for the whole body, counted from its first
// read, that applies when the handler sets no read deadline of its own. It
// stops a client that trickles data just inside the idle time from holding
// the request open. Zero or negative (the default) means no total bound; a
// deadline the handler sets through [http.ResponseController.SetReadDeadline]
// replaces it.
func WithBodyBound(d time.Duration) ReadProgressOption {
	return func(c *readProgress) { c.bound = d }
}

// WithReadClock sets the function that supplies "now" for read deadlines. A
// nil function is ignored. The default is [time.Now].
func WithReadClock(now func() time.Time) ReadProgressOption {
	return func(c *readProgress) {
		if now != nil {
			c.now = now
		}
	}
}

// ReadProgress returns middleware that gives every read of a request body an
// idle deadline, so a client that declares a body and then sends nothing (or
// stops half-way) is cut off instead of holding a goroutine and a connection.
//
// Before each read of the body the connection's read deadline is set to now
// plus the idle time ([WithReadIdle]); a read that brings no data in time
// fails with a timeout error. The bound is on progress, so a large upload
// that keeps moving is never cut off. A deadline the handler sets itself with
// [http.ResponseController.SetReadDeadline] (a per-route upload limit, say) is
// honored as the total bound: each read waits for the sooner of the idle
// deadline and the handler's, and a handler that clears it (a zero time)
// removes the bound. [WithBodyBound] adds a default total bound for handlers
// that set none. When the body has been read to its end the deadline is
// cleared, so a handler that goes on to stream a response is unaffected.
// Requests without a body get no deadline at all.
//
// A handler that answers without reading the whole body (a 401, 404 or 413,
// say) would make net/http drain up to 256 KiB of it with no deadline, both
// before the response and after the handler returns. Over HTTP/1 the guard
// therefore sets Connection: close on such a response before its final header
// is written, and sets the read deadline to now when the handler returns, so
// neither drain waits; the connection is closed. HTTP/2 needs neither (an
// unread stream is reset, not drained) and gets only the per-read deadlines.
//
// Install it outside [LimitBody] and [Recover] so the body they see is
// guarded. The writer the handler receives forwards Flush and Hijack and
// unwraps for [http.ResponseController]. Hijack clears the read deadline. The
// returned middleware is safe for concurrent use; the body and writer belong
// to one request.
func ReadProgress(opts ...ReadProgressOption) func(http.Handler) http.Handler {
	cfg := readProgress{idle: DefaultReadIdle, now: time.Now}
	for _, o := range opts {
		o(&cfg)
	}
	return func(next http.Handler) http.Handler {
		if cfg.idle <= 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body == nil || r.Body == http.NoBody {
				next.ServeHTTP(w, r)
				return
			}
			rc := http.NewResponseController(w)
			b := &progressBody{ReadCloser: r.Body, rc: rc, cfg: &cfg}
			r.Body = b
			// HTTP/2 has no drain to stop, Connection is not an HTTP/2
			// header, and a read deadline of now would reset the stream, so
			// the HTTP/1 handling is kept off it.
			h1 := r.ProtoMajor == 1
			uw := &unreadGuardWriter{ResponseWriter: w, rc: rc, body: b, h1: h1}
			next.ServeHTTP(uw, r)
			if h1 && !b.eof.Load() && !uw.hijacked.Load() {
				// The response is complete; whatever remains of the body is
				// not worth waiting for. net/http's drain fails at once and
				// closes the connection.
				_ = rc.SetReadDeadline(cfg.now())
			}
		})
	}
}

// progressBody gives each read of a request body its own deadline and clears
// it at the body's end.
type progressBody struct {
	io.ReadCloser

	rc  *http.ResponseController
	cfg *readProgress
	eof atomic.Bool

	mu     sync.Mutex
	limit  time.Time // the total bound: the handler's own deadline, or the default one started at the first read
	limSet bool      // the handler set (or cleared) the bound itself
}

// setLimit records the deadline the handler asked for and applies it at once.
func (b *progressBody) setLimit(t time.Time) error {
	b.mu.Lock()
	b.limit = t
	b.limSet = true
	b.mu.Unlock()
	if t.IsZero() {
		return nil
	}
	return b.rc.SetReadDeadline(t) //nolint:wrapcheck // passes ResponseController's error through
}

// next is the deadline for one more read: now plus idle, but never later than
// the total bound.
func (b *progressBody) next() time.Time {
	now := b.cfg.now()
	d := now.Add(b.cfg.idle)
	b.mu.Lock()
	if !b.limSet && b.limit.IsZero() && b.cfg.bound > 0 {
		b.limit = now.Add(b.cfg.bound)
	}
	l := b.limit
	b.mu.Unlock()
	if !l.IsZero() && l.Before(d) {
		return l
	}
	return d
}

func (b *progressBody) Read(p []byte) (int, error) {
	_ = b.rc.SetReadDeadline(b.next())
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		// No deadline after the end: net/http then reads the connection in
		// the background to notice a client that goes away, and a deadline
		// firing there would cancel the request's context.
		b.eof.Store(true)
		_ = b.rc.SetReadDeadline(time.Time{})
	}
	return n, err //nolint:wrapcheck // a body's errors pass through unchanged
}

// unreadGuardWriter marks a response Connection: close when its final header
// is written before the body was read to the end.
type unreadGuardWriter struct {
	http.ResponseWriter

	rc   *http.ResponseController
	body *progressBody
	h1   bool

	hijacked atomic.Bool
}

// SetReadDeadline is how a handler bounds its body: the deadline is kept as
// the total bound, instead of being overwritten by the next read.
func (w *unreadGuardWriter) SetReadDeadline(t time.Time) error { return w.body.setLimit(t) }

// commit marks the response Connection: close when the final header is
// written with the body unread. Interim responses (1xx; a 101 says Upgrade)
// are left alone.
func (w *unreadGuardWriter) commit(code int) {
	if !w.h1 || (code >= 100 && code < 200) {
		return
	}
	if !w.body.eof.Load() {
		w.Header().Set("Connection", "close")
	}
}

// WriteHeader marks the response Connection: close when needed, then forwards.
func (w *unreadGuardWriter) WriteHeader(code int) {
	w.commit(code)
	w.ResponseWriter.WriteHeader(code)
}

// Write marks the response Connection: close when needed, then forwards.
func (w *unreadGuardWriter) Write(p []byte) (int, error) {
	w.commit(http.StatusOK)
	return w.ResponseWriter.Write(p) //nolint:wrapcheck // a ResponseWriter's errors pass through unchanged
}

// Flush commits the header like Write does.
func (w *unreadGuardWriter) Flush() { _ = w.FlushError() }

// FlushError is Flush that reports failure; [http.ResponseController] prefers
// it.
func (w *unreadGuardWriter) FlushError() error {
	w.commit(http.StatusOK)
	if err := w.rc.Flush(); err != nil {
		return fmt.Errorf("httpmw: flush: %w", err)
	}
	return nil
}

// Hijack clears the read deadline and takes over the connection.
func (w *unreadGuardWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	_ = w.rc.SetReadDeadline(time.Time{})
	conn, rw, err := w.rc.Hijack()
	if err != nil {
		return nil, nil, fmt.Errorf("httpmw: hijack: %w", err)
	}
	w.hijacked.Store(true)
	return conn, rw, nil
}

// Unwrap returns the wrapped writer, for [http.ResponseController].
func (w *unreadGuardWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
