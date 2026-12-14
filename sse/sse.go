package sse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/clock"
)

// Sentinel errors. Match them with [errors.Is].
var (
	// ErrNoFlush is returned by [NewWriter] when the response writer cannot
	// flush, so events would be buffered instead of streamed. The headers and
	// the 200 status have been written by then.
	ErrNoFlush = errors.New("sse: response writer does not support flushing")
	// ErrInvalidField is returned by [Writer.Event] when the event name or id
	// contains a line break or NUL byte, which would corrupt the framing.
	ErrInvalidField = errors.New("sse: invalid event name or id")
	// ErrInvalidOption is returned by [NewWriter] for an invalid option value.
	ErrInvalidOption = errors.New("sse: invalid option")
	// ErrUnauthenticated is the [Guard] check failure that ends a stream with
	// reason [ReasonUnauthenticated]: the credential is no longer valid.
	ErrUnauthenticated = errors.New("sse: unauthenticated")
	// ErrForbidden is the [Guard] check failure that ends a stream with
	// reason [ReasonForbidden]: the credential no longer grants the stream.
	ErrForbidden = errors.New("sse: forbidden")
)

// Reasons sent in the data of a [Guard]'s final event.
const (
	// ReasonUnauthenticated: the check failed with [ErrUnauthenticated].
	ReasonUnauthenticated = "unauthenticated"
	// ReasonForbidden: the check failed with [ErrForbidden].
	ReasonForbidden = "forbidden"
	// ReasonError: the check failed with any other error.
	ReasonError = "error"
)

// EndEvent is the name of the final event a [Guard] sends.
const EndEvent = "end"

// WriterOption configures [NewWriter].
type WriterOption func(*Writer) error

// WithClock sets the clock used by [Writer.Heartbeat] and [Guard.Run]. The
// default is [clock.System]. A nil clock makes [NewWriter] return
// [ErrInvalidOption].
func WithClock(c clock.Clock) WriterOption {
	return func(w *Writer) error {
		if c == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}
		w.clk = c
		return nil
	}
}

// Writer writes one Server-Sent Events stream. Create it with [NewWriter].
// It is safe for concurrent use: each frame is written and flushed
// atomically. After a write error the connection is gone; callers should stop.
type Writer struct {
	mu  sync.Mutex
	w   http.ResponseWriter
	rc  *http.ResponseController
	clk clock.Clock
}

// NewWriter prepares w for streaming: it sets Content-Type
// "text/event-stream", Cache-Control "no-store" and X-Accel-Buffering "no",
// writes the 200 status and flushes the headers to the client.
//
// It returns [ErrInvalidOption] for a bad option, before touching w. It
// writes the headers and the 200 status before it attempts the flush, so when
// w cannot flush it returns [ErrNoFlush] (wrapped) after the status is already
// set: the caller cannot send a different status or error body afterwards.
func NewWriter(w http.ResponseWriter, opts ...WriterOption) (*Writer, error) {
	sw := &Writer{w: w, rc: http.NewResponseController(w), clk: clock.System()}
	for _, o := range opts {
		if err := o(sw); err != nil {
			return nil, err
		}
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := sw.rc.Flush(); err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			return nil, fmt.Errorf("%w: %w", ErrNoFlush, err)
		}
		return nil, fmt.Errorf("sse: flush headers: %w", err)
	}
	return sw, nil
}

// Event sends one event. name and id are optional (empty omits the field);
// they must not contain line breaks or NUL, else [ErrInvalidField] is
// returned and nothing is written. data of type string or []byte is sent as
// is; nil sends an empty data line; anything else is encoded as JSON. Line
// breaks (\n, \r\n, \r) in data become separate data lines, which clients
// join back with \n.
func (w *Writer) Event(name, id string, data any) error {
	if !validField(name) || !validField(id) {
		return ErrInvalidField
	}
	var payload string
	switch v := data.(type) {
	case nil:
	case string:
		payload = v
	case []byte:
		payload = string(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("sse: encode event data: %w", err)
		}
		payload = string(b)
	}
	var b strings.Builder
	if name != "" {
		b.WriteString("event: " + name + "\n")
	}
	if id != "" {
		b.WriteString("id: " + id + "\n")
	}
	for _, line := range splitLines(payload) {
		b.WriteString("data: " + line + "\n")
	}
	b.WriteString("\n")
	return w.write(b.String())
}

// Comment sends a comment frame, which clients ignore. Line breaks in text
// produce one comment line each.
func (w *Writer) Comment(text string) error {
	var b strings.Builder
	for _, line := range splitLines(text) {
		b.WriteString(": " + line + "\n")
	}
	b.WriteString("\n")
	return w.write(b.String())
}

// Retry tells the client how long to wait before reconnecting, with
// millisecond precision. Durations under one millisecond are sent as 0.
func (w *Writer) Retry(d time.Duration) error {
	return w.write("retry: " + strconv.FormatInt(max(d.Milliseconds(), 0), 10) + "\n\n")
}

// Heartbeat sends a comment every interval until ctx ends or a write fails,
// so idle connections survive proxy timeouts. It blocks, so run it in its
// own goroutine. It returns nil when ctx ends and the write error otherwise;
// a non-positive interval returns nil immediately.
func (w *Writer) Heartbeat(ctx context.Context, every time.Duration) error {
	if every <= 0 {
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-w.clk.After(every):
		}
		if err := w.Comment("heartbeat"); err != nil {
			return err
		}
	}
}

func (w *Writer) write(frame string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := io.WriteString(w.w, frame); err != nil {
		return fmt.Errorf("sse: write: %w", err)
	}
	if err := w.rc.Flush(); err != nil {
		return fmt.Errorf("sse: flush: %w", err)
	}
	return nil
}

// LastEventID returns the id a reconnecting client asks to resume after: the
// Last-Event-ID header, else the lastEventId query parameter (for clients
// that cannot set headers). It returns "" when absent or when the value
// contains a line break or NUL.
func LastEventID(r *http.Request) string {
	v := r.Header.Get("Last-Event-ID")
	if v == "" {
		v = r.URL.Query().Get("lastEventId")
	}
	if !validField(v) {
		return ""
	}
	return v
}

// Guard re-checks a stream's authorization and ends it when the check fails.
// The zero Guard is valid and only waits for the context. Guard is safe for
// concurrent use if its Check is.
type Guard struct {
	// Check authorizes the stream. A nil error lets it continue. Failing with
	// [ErrUnauthenticated] or [ErrForbidden] (wrapped is fine) selects that
	// reason for the final event; any other error uses [ReasonError].
	Check func(ctx context.Context) error
	// Signal triggers an immediate re-check for every receive, for example
	// when a revocation committed. A closed channel is ignored. Nil disables.
	// Each receive restarts the Every interval.
	Signal <-chan struct{}
	// Every is the periodic re-check interval, measured on the writer's
	// clock, restarted after every signal receive. Zero or negative disables
	// periodic checks.
	Every time.Duration
}

// Run blocks, calling Check on every signal and every interval. It returns
// nil when ctx ends. When Check fails, Run sends a final [EndEvent] event
// whose data is {"reason": ...} and returns the Check error wrapped, so the
// caller can stop its event loop. Cancel the stream's context after Run
// returns to stop sibling goroutines. A failure writing the final event is
// joined to the returned error.
func (g Guard) Run(ctx context.Context, w *Writer) error {
	if g.Check == nil {
		<-ctx.Done()
		return nil
	}
	signal := g.Signal
	for {
		var tick <-chan time.Time
		if g.Every > 0 {
			tick = w.clk.After(g.Every)
		}
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-signal:
			if !ok {
				signal = nil
			}
		case <-tick:
		}
		if err := g.Check(ctx); err != nil {
			select {
			case <-ctx.Done():
				return nil // the stream ended while checking
			default:
			}
			final := w.Event(EndEvent, "", map[string]string{"reason": reasonOf(err)})
			return errors.Join(fmt.Errorf("sse: guard closed stream: %w", err), final)
		}
	}
}

func reasonOf(err error) string {
	switch {
	case errors.Is(err, ErrUnauthenticated):
		return ReasonUnauthenticated
	case errors.Is(err, ErrForbidden):
		return ReasonForbidden
	default:
		return ReasonError
	}
}

func validField(s string) bool { return !strings.ContainsAny(s, "\n\r\x00") }

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Split(s, "\n")
}
