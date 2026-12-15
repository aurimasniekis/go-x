package changefeed

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/sse"
)

// Defaults of [Handler].
const (
	defaultBatch     = 200
	defaultHeartbeat = 30 * time.Second
	wakeQueue        = 64
)

// Event names sent by [Handler].
const (
	// EventChange carries one [Change]; its id is the sequence number.
	EventChange = "change"
	// EventGap says changes were pruned after the client's position.
	EventGap = "gap"
	// EventPosition reports the newest sequence number for a live=1 start.
	EventPosition = "position"
)

// HandlerOption configures [Handler].
type HandlerOption func(*handler)

// WithFilter sets a predicate that decides, per change, whether the stream's
// client may see it; false skips the change. ctx is the request context, so
// an authentication middleware's values are available. The default shows
// every change. A nil function is ignored.
func WithFilter(fn func(ctx context.Context, c Change) bool) HandlerOption {
	return func(h *handler) {
		if fn != nil {
			h.filter = fn
		}
	}
}

// WithHeartbeat sets how often a comment frame keeps idle connections alive.
// A non-positive interval disables heartbeats. The default is 30 seconds.
func WithHeartbeat(d time.Duration) HandlerOption {
	return func(h *handler) { h.heartbeat = d }
}

// WithBatch sets how many changes are read per query while catching up. A
// value below 1 is ignored. The default is 200.
func WithBatch(n int) HandlerOption {
	return func(h *handler) {
		if n >= 1 {
			h.batch = n
		}
	}
}

// WithStreamClock sets the clock used for heartbeats and the guard's
// interval, for tests with a fake clock. A nil clock is ignored. The default
// is the system clock. (The recorder's [WithClock] is a different option: it
// sets the time of recorded changes.)
func WithStreamClock(c clock.Clock) HandlerOption {
	return func(h *handler) {
		if c != nil {
			h.clk = c
		}
	}
}

// WithStreamTable sets the table the stream reads. The default is
// [DefaultTable]. An invalid name makes the handler answer 500. Give
// [Recorder] the same name with [WithTable].
func WithStreamTable(name string) HandlerOption {
	return func(h *handler) { h.table = Table(name) }
}

// WithPollEvery makes an open stream also look for new changes every d, in
// addition to the bus wake-ups. Use it when another process writes to the same
// SQLite file (a CLI, a second server): its commits never reach this process's
// bus, so without polling a stream would only see them on reconnect. A
// non-positive d (the default) disables polling. The interval is measured on
// the clock of [WithStreamClock]. Polling also works with a nil bus.
func WithPollEvery(d time.Duration) HandlerOption {
	return func(h *handler) { h.poll = d }
}

// WithGuard re-checks authorization while a stream is open. fn runs once
// per stream with the request and returns the [sse.Guard] to run beside it;
// when its check fails the guard sends the final "end" event and the stream
// closes. A nil function is ignored.
func WithGuard(fn func(r *http.Request) sse.Guard) HandlerOption {
	return func(h *handler) {
		if fn != nil {
			h.guard = fn
		}
	}
}

type handler struct {
	q         Querier
	bus       *pubsub.Bus[Change]
	filter    func(context.Context, Change) bool
	heartbeat time.Duration
	poll      time.Duration
	table     Table
	batch     int
	clk       clock.Clock
	guard     func(*http.Request) sse.Guard
}

// Handler returns the HTTP endpoint that streams the log as Server-Sent
// Events. Mount it for GET only and put authentication in front of it.
//
// The position comes from the after query parameter, else Last-Event-ID
// (header, or the lastEventId query parameter): the stream replays every
// retained change after it. With live=1 and no position it replays nothing,
// sends a "position" event with the newest sequence number and then follows
// live. A malformed or negative position gets 400 before any stream starts.
//
// When the position is older than the oldest retained change, or beyond the
// newest one (the log was rewound by a restore), the stream sends "gap" with
// {"after":N,"oldest":M} before continuing; the client must re-list. A
// position of 0 never gaps. A fully pruned log reports a gap to any client
// that has a position, which only costs a re-list.
//
// Changes written by another process do not wake the bus: add
// [WithPollEvery] to pick them up.
//
// The handler subscribes to bus (topic [Topic]) before it reads the log, so
// no commit is missed, and reads again on every wake-up. With a nil bus it
// catches up once and then only sends heartbeats. q is read-only here: with
// SQLite pass the reader pool. A write error ends the stream. The handler is
// safe for concurrent use.
func Handler(q Querier, bus *pubsub.Bus[Change], opts ...HandlerOption) http.Handler {
	h := &handler{q: q, bus: bus, heartbeat: defaultHeartbeat, batch: defaultBatch, clk: clock.System(), table: DefaultTable}
	for _, o := range opts {
		if o != nil {
			o(h)
		}
	}
	return h
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := h.table.check(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	after, hasPos, ok := position(r)
	if !ok {
		http.Error(w, "changefeed: after must be a non-negative integer", http.StatusBadRequest)
		return
	}
	var wake <-chan Change
	if h.bus != nil {
		sub := h.bus.Subscribe(wakeQueue, Topic)
		defer sub.Close()
		wake = sub.C()
	}
	sw, err := sse.NewWriter(w, sse.WithClock(h.clk))
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	if h.heartbeat > 0 {
		wg.Go(func() { _ = sw.Heartbeat(ctx, h.heartbeat) })
	}
	if h.guard != nil {
		g := h.guard(r)
		wg.Go(func() {
			if g.Run(ctx, sw) != nil {
				cancel()
			}
		})
	}

	if after, err = h.start(ctx, sw, r, after, hasPos); err != nil {
		return
	}
	if after, err = h.catchUp(ctx, sw, after); err != nil {
		return
	}
	for {
		var tick <-chan time.Time
		if h.poll > 0 {
			tick = h.clk.After(h.poll)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick:
			if after, err = h.catchUp(ctx, sw, after); err != nil {
				return
			}
		case _, open := <-wake:
			if !open {
				wake = nil
				continue
			}
			if after, err = h.catchUp(ctx, sw, after); err != nil {
				return
			}
		}
	}
}

// start handles the rewound-log gap and the live=1 position event.
func (h *handler) start(ctx context.Context, sw *sse.Writer, r *http.Request, after int64, hasPos bool) (int64, error) {
	latest, err := h.table.Latest(ctx, h.q)
	if err != nil {
		return after, err
	}
	if after > latest {
		if err := sw.Event(EventGap, "", map[string]int64{"after": after, "oldest": latest + 1}); err != nil {
			return after, err
		}
		after = latest
	}
	if !hasPos && r.URL.Query().Get("live") == "1" {
		after = latest
		return after, sw.Event(EventPosition, strconv.FormatInt(latest, 10), map[string]int64{"seq": latest})
	}
	return after, nil
}

// catchUp sends every retained change after the position that the filter
// allows, preceded by a gap event when the position is behind the log, and
// returns the new position.
func (h *handler) catchUp(ctx context.Context, sw *sse.Writer, after int64) (int64, error) {
	oldest, err := h.table.Oldest(ctx, h.q)
	if err != nil {
		return after, err
	}
	if oldest > 0 && after > 0 && after < oldest-1 {
		if err := sw.Event(EventGap, "", map[string]int64{"after": after, "oldest": oldest}); err != nil {
			return after, err
		}
	}
	for {
		batch, err := h.table.Since(ctx, h.q, after, h.batch)
		if err != nil {
			return after, err
		}
		for _, c := range batch {
			after = c.Seq
			if h.filter != nil && !h.filter(ctx, c) {
				continue
			}
			if err := sw.Event(EventChange, strconv.FormatInt(c.Seq, 10), c); err != nil {
				return after, err
			}
		}
		if len(batch) < h.batch {
			return after, nil
		}
	}
}

// position parses the client's position. ok is false when it is malformed.
func position(r *http.Request) (after int64, has, ok bool) {
	v := r.URL.Query().Get("after")
	if v == "" {
		v = sse.LastEventID(r)
	}
	if v == "" {
		return 0, false, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, false, false
	}
	return n, true, true
}
