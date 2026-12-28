package changefeed

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sse"
)

// Defaults of [Handler].
const (
	defaultBatch     = 200
	defaultHeartbeat = 30 * time.Second
	wakeQueue        = 64
)

// Limits of the live=1&within=S start of [Handler]. Above either one the
// position event has no "within" and the client fetches again.
const (
	// maxWithin is the longest time, in seconds, a stream looks back.
	maxWithin = 300
	// maxReplay is the most changes such a start replays: beyond it, fetching
	// the data again is cheaper.
	maxReplay = 1000
)

// Event names sent by [Handler].
const (
	// EventChange carries one [Change]; its id is the sequence number.
	EventChange = "change"
	// EventGap says changes were pruned after the client's position.
	EventGap = "gap"
	// EventPosition reports where a live=1 start begins: its id is N and its
	// data {"seq":N}, N being the newest sequence number. When the request's
	// within=S is covered, the data is {"seq":N,"within":S,"latest":M}
	// instead and N is the position before the first replayed change, not the
	// newest one: the changes after N follow. M is the newest sequence number
	// at that moment: changes up to M are replayed, later ones are live. A
	// client that sent within and finds none in the data must fetch its data
	// again. See [Handler].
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

// WithStreamClock sets the clock used for heartbeats, the guard's interval,
// the poll interval of [WithPollEvery] and "now" of a within=S start, for
// tests with a fake clock. A nil clock is ignored. The default is the system
// clock. (The recorder's [WithClock] is a different option: it sets the time
// of recorded changes. within=S compares that time with this clock, so both
// must follow the same time.)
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
// live; within=S changes that, see below. A malformed or negative position
// gets 400 before any stream starts.
//
// # Changes of the last seconds
//
// A change committed after the client fetched its data and before it opened
// a live=1 stream does not arrive. To get it, the client adds within=S, a
// whole number of seconds: how long ago its first request began, plus a
// margin. It counts only with live=1 and no position (a position wins, so a
// reconnect resumes normally), and then a malformed or negative value gets
// 400. When the request is covered, the "position" event is
// {"seq":N,"within":S,"latest":M} with id N, the position before the first
// change of the last S seconds, followed by the changes after N and then live
// ones. M is the newest sequence number at that moment: changes up to M are
// replayed, later ones are live, and N equals M when there is nothing to
// replay. It is not covered when S is above 300, when more than 1000 changes
// were recorded in that time, or when the log does not reach back that far (it was pruned,
// or is empty); then the event is {"seq":N} with the newest N, the stream goes
// on live, and the client must fetch again. No "gap" is sent for this.
//
// The client's side of it:
//
//   - To tell a replayed change from a new one, compare its sequence number
//     with M. Do not wait for M itself to arrive, because [WithFilter] may
//     hide it.
//   - A reconnect sends no "position", so keep the first M: a change after it
//     that was missed while disconnected is new to the page.
//   - Replayed changes may already be in the fetched data. That is harmless
//     when the client re-reads the resource a change names.
//   - [Change.At] is when [Recorder.Record] ran, before the commit. The margin
//     must cover the longest write transaction, and a clock that jumps on the
//     server can hide a change.
//   - EventSource repeats the same URL on reconnect. If the connection failed
//     before the first "position", within is too short by then: open a new
//     EventSource with a new value.
//
// The exact way needs no clock: the server reads [Latest] before it reads the
// page's data and sends that number along, and the client opens the stream
// with after=<number>. Note that after=0 replays the whole retained log.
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
	within, ok := lookBackParam(r, hasPos)
	if !ok {
		http.Error(w, "changefeed: within must be a non-negative integer", http.StatusBadRequest)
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

	if after, err = h.start(ctx, sw, r, after, hasPos, within); err != nil {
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
func (h *handler) start(ctx context.Context, sw *sse.Writer, r *http.Request, after int64, hasPos bool, within int64) (int64, error) {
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
		data := map[string]int64{"seq": after}
		if within >= 0 {
			n, newest, covered, err := h.lookBack(ctx, within)
			if err != nil {
				return after, err
			}
			if covered {
				return n, sw.Event(EventPosition, strconv.FormatInt(n, 10),
					replayPosition{Seq: n, Within: within, Latest: newest})
			}
		}
		return after, sw.Event(EventPosition, strconv.FormatInt(after, 10), data)
	}
	return after, nil
}

// replayPosition is the data of a "position" event whose within=S is covered.
type replayPosition struct {
	Seq    int64 `json:"seq"`
	Within int64 `json:"within"`
	Latest int64 `json:"latest"`
}

// lookBack finds the position before the first change of the last seconds, so
// that the changes after it are those to replay. newest is the newest sequence
// number the same query saw. covered is false when that replay is above a limit
// or the log does not reach back that far.
func (h *handler) lookBack(ctx context.Context, seconds int64) (after, newest int64, covered bool, err error) {
	if seconds > maxWithin {
		return 0, 0, false, nil
	}
	cutoff := sqlitedb.Millis(h.clk.Now()) - seconds*1000
	rows, err := h.q.QueryContext(ctx,
		"SELECT seq, at FROM "+string(h.table)+" ORDER BY seq DESC LIMIT ?", maxReplay+1)
	if err != nil {
		return 0, 0, false, fmt.Errorf("changefeed: look back: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var read, oldest int64
	for rows.Next() {
		var seq, at int64
		if err := rows.Scan(&seq, &at); err != nil {
			return 0, 0, false, fmt.Errorf("changefeed: look back: %w", err)
		}
		if read == 0 {
			newest = seq // the first row
		}
		if at < cutoff {
			return seq, newest, true, nil
		}
		read, oldest = read+1, seq
	}
	if err := rows.Err(); err != nil {
		return 0, 0, false, fmt.Errorf("changefeed: look back: %w", err)
	}
	// Every row is that new. From 0 only if the query saw them all and nothing
	// was ever pruned.
	return 0, newest, read <= maxReplay && oldest == 1, nil
}

// lookBackParam parses the within parameter of a live=1 start without a
// position. It returns -1 when the request has none or it does not count, and
// ok false when it is malformed.
func lookBackParam(r *http.Request, hasPos bool) (seconds int64, ok bool) {
	q := r.URL.Query()
	v := q.Get("within")
	if v == "" || hasPos || q.Get("live") != "1" {
		return -1, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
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
