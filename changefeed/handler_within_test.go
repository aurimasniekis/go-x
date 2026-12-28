package changefeed_test

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/clock"
)

// timedEnv is an env whose recorder and handler follow one fake clock.
type timedEnv struct {
	*env
	clk *clock.Fake
}

func newTimedEnv(t *testing.T) *timedEnv {
	t.Helper()
	clk := clock.NewFake(time.UnixMilli(1_000_000_000))
	return &timedEnv{env: newEnv(t, changefeed.WithClock(clk.Now)), clk: clk}
}

func (e *timedEnv) live(q changefeed.Querier, opts ...changefeed.HandlerOption) http.Handler {
	opts = append([]changefeed.HandlerOption{changefeed.WithStreamClock(e.clk), changefeed.WithHeartbeat(0)}, opts...)
	return changefeed.Handler(q, e.bus, opts...)
}

// recordN records n changes at the clock's current time, in transactions short
// enough for sqlitetest's write-lock limit under the race detector.
func (e *timedEnv) recordN(t *testing.T, n int) {
	t.Helper()
	const batch = 100
	for n > 0 {
		changes := make([]changefeed.Change, min(n, batch))
		for i := range changes {
			changes[i] = ch("x")
		}
		e.record(t, changes...)
		n -= len(changes)
	}
}

func (e *timedEnv) prune(t *testing.T, before int64) {
	t.Helper()
	if _, err := changefeed.Prune(t.Context(), e.db.Write(), before); err != nil {
		t.Fatal(err)
	}
}

func wantPosition(t *testing.T, s *stream, seq int, data string) {
	t.Helper()
	if f := s.nextEvent(); f.Event != "position" || f.ID != strconv.Itoa(seq) || f.Data != data {
		t.Fatalf("got %+v, want position %d %s", f, seq, data)
	}
}

func wantChanges(t *testing.T, s *stream, from, to int) {
	t.Helper()
	for seq := from; seq <= to; seq++ {
		if f := s.nextEvent(); f.Event != "change" || f.ID != strconv.Itoa(seq) {
			t.Fatalf("got %+v, want change %d", f, seq)
		}
	}
}

func TestWithin(t *testing.T) {
	t.Parallel()
	// after makes a change and then lets d pass.
	after := func(d time.Duration) func(*testing.T, *timedEnv) {
		return func(t *testing.T, e *timedEnv) {
			t.Helper()
			e.recordN(t, 1)
			e.clk.Advance(d)
		}
	}
	tests := []struct {
		name  string
		setup func(*testing.T, *timedEnv)
		query string
		seq   int // position id
		data  string
		last  int // newest change before the connection
	}{
		{
			"change just before the connection",
			func(t *testing.T, e *timedEnv) {
				t.Helper()
				after(time.Minute)(t, e)
				after(time.Millisecond)(t, e)
			},
			"live=1&within=10", 1, `{"seq":1,"within":10,"latest":2}`, 2,
		},
		{"exactly at the edge", func(t *testing.T, e *timedEnv) {
			t.Helper()
			after(time.Minute)(t, e)
			after(10*time.Second)(t, e)
		}, "live=1&within=10", 1, `{"seq":1,"within":10,"latest":2}`, 2},
		{"just outside the edge", func(t *testing.T, e *timedEnv) {
			t.Helper()
			after(time.Minute)(t, e)
			after(10*time.Second+time.Millisecond)(t, e)
		}, "live=1&within=10", 2, `{"seq":2,"within":10,"latest":2}`, 2},
		{"nothing in the time", after(time.Minute), "live=1&within=10", 1, `{"seq":1,"within":10,"latest":1}`, 1},
		{"never pruned, all inside", func(t *testing.T, e *timedEnv) {
			t.Helper()
			e.recordN(t, 3)
		}, "live=1&within=10", 0, `{"seq":0,"within":10,"latest":3}`, 3},
		{"zero seconds", after(time.Millisecond), "live=1&within=0", 1, `{"seq":1,"within":0,"latest":1}`, 1},
		{"at the time limit", after(300 * time.Second), "live=1&within=300", 0, `{"seq":0,"within":300,"latest":1}`, 1},
		{"above the time limit", after(time.Second), "live=1&within=301", 1, `{"seq":1}`, 1},
		{"at the change limit", func(t *testing.T, e *timedEnv) {
			t.Helper()
			after(time.Minute)(t, e)
			e.recordN(t, 1000)
		}, "live=1&within=10", 1, `{"seq":1,"within":10,"latest":1001}`, 1001},
		{"at the change limit, from 0", func(t *testing.T, e *timedEnv) {
			t.Helper()
			e.recordN(t, 1000)
		}, "live=1&within=10", 0, `{"seq":0,"within":10,"latest":1000}`, 1000},
		{"above the change limit", func(t *testing.T, e *timedEnv) {
			t.Helper()
			after(time.Minute)(t, e)
			e.recordN(t, 1001)
		}, "live=1&within=10", 1002, `{"seq":1002}`, 1002},
		{"above the change limit, never pruned", func(t *testing.T, e *timedEnv) {
			t.Helper()
			e.recordN(t, 1001)
		}, "live=1&within=10", 1001, `{"seq":1001}`, 1001},
		{"pruned inside the time", func(t *testing.T, e *timedEnv) {
			t.Helper()
			e.recordN(t, 3)
			e.prune(t, 2)
		}, "live=1&within=10", 3, `{"seq":3}`, 3},
		{"empty log", func(*testing.T, *timedEnv) {}, "live=1&within=10", 0, `{"seq":0}`, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newTimedEnv(t)
			tt.setup(t, e)
			s := connect(t, e.live(e.db.Read()), tt.query, nil)
			wantPosition(t, s, tt.seq, tt.data)
			// Covered starts replay what follows the position; the others
			// nothing. Either way the next change follows.
			wantChanges(t, s, tt.seq+1, tt.last)
			e.recordN(t, 1)
			wantChanges(t, s, tt.last+1, tt.last+1)
		})
	}
}

// pause blocks the first query for the oldest change, which the stream makes
// after it found its start and before it replays.
type pause struct {
	changefeed.Querier
	once             sync.Once
	reached, release chan struct{}
}

func newPause(q changefeed.Querier) *pause {
	return &pause{Querier: q, reached: make(chan struct{}), release: make(chan struct{})}
}

func (p *pause) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, "MIN(seq)") {
		p.once.Do(func() {
			close(p.reached)
			select {
			case <-p.release:
			case <-ctx.Done():
			}
		})
	}
	return p.Querier.QueryRowContext(ctx, query, args...)
}

// while runs fn while the stream is paused.
func (p *pause) while(t *testing.T, fn func()) {
	t.Helper()
	select {
	case <-p.reached:
	case <-t.Context().Done():
		t.Fatal("the stream did not get to its replay")
	}
	fn()
	close(p.release)
}

func TestWithinChangeWhileStarting(t *testing.T) {
	t.Parallel()
	e := newTimedEnv(t)
	e.recordN(t, 1)
	e.clk.Advance(time.Minute)
	e.recordN(t, 1)
	q := newPause(e.db.Read())
	s := connect(t, e.live(q), "live=1&within=10", nil)
	wantPosition(t, s, 1, `{"seq":1,"within":10,"latest":2}`)
	// Change 2 is up to latest, so replayed; 3 is above it, so live.
	q.while(t, func() { e.recordN(t, 1) })
	wantChanges(t, s, 2, 3)
	// A repeat of 2 or 3 would arrive before 4.
	e.recordN(t, 1)
	wantChanges(t, s, 4, 4)
}

// pauseLookBack blocks the window query of a within=S start, which the stream
// makes after it read the newest change.
type pauseLookBack struct{ *pause }

func (p pauseLookBack) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, "ORDER BY seq DESC") {
		p.once.Do(func() {
			close(p.reached)
			select {
			case <-p.release:
			case <-ctx.Done():
			}
		})
	}
	return p.Querier.QueryContext(ctx, query, args...)
}

func (p pauseLookBack) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return p.Querier.QueryRowContext(ctx, query, args...)
}

func TestWithinChangeBeforeLookBack(t *testing.T) {
	t.Parallel()
	e := newTimedEnv(t)
	e.recordN(t, 1)
	e.clk.Advance(time.Minute)
	e.recordN(t, 1)
	q := pauseLookBack{newPause(e.db.Read())}
	s := connect(t, e.live(q), "live=1&within=10", nil)
	// The newest change was already read as 2: latest must count 3 too.
	q.while(t, func() { e.recordN(t, 1) })
	wantPosition(t, s, 1, `{"seq":1,"within":10,"latest":3}`)
	wantChanges(t, s, 2, 3)
	e.recordN(t, 1)
	wantChanges(t, s, 4, 4)
}

// windowQuery answers the window query of a within=S start with another one.
type windowQuery struct {
	changefeed.Querier
	query string
}

func (w windowQuery) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, "ORDER BY seq DESC") {
		query = w.query
	}
	return w.Querier.QueryContext(ctx, query, args...)
}

func TestWithinLookBackError(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, query string }{
		{"query", "SELECT missing, ?"},
		{"scan", "SELECT 'x', ?"},
		// The second row overflows, after the first one was read.
		{"rows", "SELECT 2, 9000000000000000000 UNION ALL SELECT abs(-9223372036854775808), ?"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newTimedEnv(t)
			e.recordN(t, 1)
			s := connect(t, e.live(windowQuery{e.db.Read(), tt.query}), "live=1&within=10", nil)
			// No position: the stream ends.
			if s.sc.Scan() {
				t.Fatalf("got %q, want the end of the stream", s.sc.Text())
			}
			if err := s.sc.Err(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWithinPruneWhileStarting(t *testing.T) {
	t.Parallel()
	e := newTimedEnv(t)
	e.recordN(t, 1)
	e.clk.Advance(time.Minute)
	e.recordN(t, 3)
	q := newPause(e.db.Read())
	s := connect(t, e.live(q), "live=1&within=10", nil)
	wantPosition(t, s, 1, `{"seq":1,"within":10,"latest":4}`)
	q.while(t, func() { e.prune(t, 4) })
	if f := s.nextEvent(); f.Event != "gap" || f.Data != `{"after":1,"oldest":4}` {
		t.Fatalf("got %+v, want gap", f)
	}
	wantChanges(t, s, 4, 4)
}

func TestWithinResume(t *testing.T) {
	t.Parallel()
	e := newTimedEnv(t)
	e.recordN(t, 1)
	e.clk.Advance(time.Minute)
	e.recordN(t, 3)
	q := newPause(e.db.Read())
	h := e.live(q)
	s := connect(t, h, "live=1&within=10", nil)
	wantPosition(t, s, 1, `{"seq":1,"within":10,"latest":4}`)
	// The connection is lost before any replayed change was sent.
	if err := s.resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	// EventSource repeats the URL and adds the id: the position wins, so
	// there is no position event, however old within is by now.
	e.clk.Advance(time.Hour)
	s = connect(t, h, "live=1&within=10", map[string]string{"Last-Event-ID": "1"})
	wantChanges(t, s, 2, 4)
}

func TestWithinFilter(t *testing.T) {
	t.Parallel()
	e := newTimedEnv(t)
	e.record(t, ch("hidden"), ch("shown"), ch("hidden"), ch("shown"))
	s := connect(t, e.live(e.db.Read(), changefeed.WithFilter(func(_ context.Context, c changefeed.Change) bool {
		return c.ID != "hidden"
	})), "live=1&within=10", nil)
	wantPosition(t, s, 0, `{"seq":0,"within":10,"latest":4}`)
	wantChanges(t, s, 2, 2)
	wantChanges(t, s, 4, 4)
}

// The newest change counts in latest although the client never gets it.
func TestWithinNewestHidden(t *testing.T) {
	t.Parallel()
	e := newTimedEnv(t)
	e.record(t, ch("shown"), ch("hidden"))
	s := connect(t, e.live(e.db.Read(), changefeed.WithFilter(func(_ context.Context, c changefeed.Change) bool {
		return c.ID != "hidden"
	})), "live=1&within=10", nil)
	wantPosition(t, s, 0, `{"seq":0,"within":10,"latest":2}`)
	wantChanges(t, s, 1, 1)
	e.recordN(t, 1)
	wantChanges(t, s, 3, 3)
}

func TestWithinParameter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, query string
		status      int
		want        string // the first frame, line by line
	}{
		{"live without within", "live=1", http.StatusOK, "event: position\nid: 2\ndata: {\"seq\":2}"},
		{"empty", "live=1&within=", http.StatusOK, "event: position\nid: 2\ndata: {\"seq\":2}"},
		{"after wins", "live=1&within=10&after=1", http.StatusOK, "event: change\nid: 2\n"},
		{"lastEventId wins", "live=1&within=10&lastEventId=1", http.StatusOK, "event: change\nid: 2\n"},
		{"ignored with a position", "live=1&within=x&after=1", http.StatusOK, "event: change\nid: 2\n"},
		{"without live", "within=10", http.StatusOK, "event: change\nid: 1\n"},
		{"ignored without live", "within=-1", http.StatusOK, "event: change\nid: 1\n"},
		{"not a number", "live=1&within=x", http.StatusBadRequest, ""},
		{"fraction", "live=1&within=1.5", http.StatusBadRequest, ""},
		{"negative", "live=1&within=-1", http.StatusBadRequest, ""},
		{"overflow", "live=1&within=99999999999999999999", http.StatusBadRequest, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newTimedEnv(t)
			e.record(t, ch("1"), ch("2"))
			s := connect(t, e.live(e.db.Read()), tt.query, nil)
			if s.resp.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d", s.resp.StatusCode, tt.status)
			}
			if tt.want == "" {
				return
			}
			var lines []string
			for s.sc.Scan() && s.sc.Text() != "" {
				lines = append(lines, s.sc.Text())
			}
			got := strings.Join(lines, "\n")
			// A position frame is compared whole, a change frame up to its data.
			if strings.HasSuffix(tt.want, "\n") && strings.HasPrefix(got, tt.want) {
				return
			}
			if got != tt.want {
				t.Fatalf("frame = %q, want %q", got, tt.want)
			}
		})
	}
}
