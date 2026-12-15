package changefeed_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sse"
)

func (e *env) handler(opts ...changefeed.HandlerOption) http.Handler {
	return changefeed.Handler(e.db.Read(), e.bus, opts...)
}

func TestReplay(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		query  string
		header map[string]string
		want   []string // change ids, then gap marker "gap" first when expected
	}{
		{"from start", "", nil, []string{"1", "2", "3", "4", "5"}},
		{"after query", "after=2", nil, []string{"3", "4", "5"}},
		{"last-event-id header", "", map[string]string{"Last-Event-ID": "3"}, []string{"4", "5"}},
		{"lastEventId query", "lastEventId=4", nil, []string{"5"}},
		{"after wins over header", "after=4", map[string]string{"Last-Event-ID": "1"}, []string{"5"}},
		{"after newest", "after=5", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.record(t, ch("1"), ch("2"), ch("3"), ch("4"), ch("5"))
			// WithBatch(2) makes the replay span several queries.
			s := connect(t, e.handler(changefeed.WithBatch(2), changefeed.WithHeartbeat(0)), tt.query, tt.header)
			for _, id := range tt.want {
				f := s.nextEvent()
				if f.Event != "change" || f.ID != id {
					t.Fatalf("got %+v, want change %s", f, id)
				}
			}
			// A change recorded now arrives next, so nothing extra was sent.
			e.record(t, ch("6"))
			if f := s.nextEvent(); f.Event != "change" || f.ID != "6" {
				t.Fatalf("got %+v, want change 6", f)
			}
		})
	}
}

func TestChangeData(t *testing.T) {
	t.Parallel()
	e := newEnv(t, changefeed.WithClock(func() time.Time { return time.UnixMilli(1234) }))
	e.record(t, changefeed.Change{Scope: "s", Type: "doc", ID: "a", Action: "updated", Version: 7})
	f := connect(t, e.handler(), "", nil).nextEvent()
	want := `{"seq":1,"at":1234,"scope":"s","type":"doc","id":"a","action":"updated","version":7}`
	if f.Event != "change" || f.ID != "1" || f.Data != want {
		t.Fatalf("got %+v", f)
	}
}

func TestGap(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		after     int64
		wantGap   string // data, empty for no gap
		firstID   string // first change after the gap
		pruneUpTo int64  // prune sequence numbers below this
	}{
		{"pruned past position", 1, `{"after":1,"oldest":4}`, "4", 4},
		{"position just before oldest", 3, "", "4", 4},
		{"position zero never gaps", 0, "", "4", 4},
		{"nothing pruned", 2, "", "3", 0},
		{"beyond newest (rewound)", 99, `{"after":99,"oldest":6}`, "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.record(t, ch("1"), ch("2"), ch("3"), ch("4"), ch("5"))
			if tt.pruneUpTo > 0 {
				if _, err := changefeed.Prune(t.Context(), e.db.Write(), tt.pruneUpTo); err != nil {
					t.Fatal(err)
				}
			}
			s := connect(t, e.handler(), "after="+strconv.FormatInt(tt.after, 10), nil)
			if tt.wantGap != "" {
				if f := s.nextEvent(); f.Event != "gap" || f.Data != tt.wantGap || f.ID != "" {
					t.Fatalf("got %+v, want gap %s", f, tt.wantGap)
				}
			}
			if tt.firstID == "" {
				e.record(t, ch("6"))
				tt.firstID = "6"
			}
			if f := s.nextEvent(); f.Event != "change" || f.ID != tt.firstID {
				t.Fatalf("got %+v, want change %s", f, tt.firstID)
			}
		})
	}
}

func TestGapWhileOpen(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.record(t, ch("1"))
	s := connect(t, e.handler(), "", nil)
	if f := s.nextEvent(); f.ID != "1" {
		t.Fatalf("got %+v", f)
	}
	// The stream is idle at position 1; the log is pruned past it before
	// the next change wakes it.
	e.record(t, ch("2"), ch("3"))
	if _, err := changefeed.Prune(t.Context(), e.db.Write(), 3); err != nil {
		t.Fatal(err)
	}
	e.record(t, ch("4"))
	// Racing the wake-ups, the stream may deliver 2 before the prune is
	// seen, or report a gap first; either way it reaches 4 and never goes
	// backwards.
	last := int64(1)
	for {
		f := s.nextEvent()
		if f.Event == "gap" {
			continue
		}
		seq, _ := strconv.ParseInt(f.ID, 10, 64)
		if seq <= last {
			t.Fatalf("seq %d after %d", seq, last)
		}
		if last = seq; last == 4 {
			return
		}
	}
}

func TestLive(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		query string
		want  string // position id
	}{
		{"live starts at newest", "live=1", "2"},
		{"live ignored with position", "live=1&after=1", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.record(t, ch("1"), ch("2"))
			s := connect(t, e.handler(), tt.query, nil)
			if tt.want != "" {
				f := s.nextEvent()
				if f.Event != "position" || f.ID != tt.want || f.Data != `{"seq":2}` {
					t.Fatalf("got %+v", f)
				}
			} else if f := s.nextEvent(); f.Event != "change" || f.ID != "2" {
				t.Fatalf("got %+v", f)
			}
			e.record(t, ch("3"))
			if f := s.nextEvent(); f.Event != "change" || f.ID != "3" {
				t.Fatalf("got %+v", f)
			}
		})
	}
}

func TestLiveEmptyLog(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := connect(t, e.handler(), "live=1", nil)
	if f := s.nextEvent(); f.Event != "position" || f.ID != "0" {
		t.Fatalf("got %+v", f)
	}
	e.record(t, ch("1"))
	if f := s.nextEvent(); f.ID != "1" {
		t.Fatalf("got %+v", f)
	}
}

func TestRollbackProducesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := connect(t, e.handler(), "live=1", nil)
	if f := s.nextEvent(); f.Event != "position" {
		t.Fatalf("got %+v", f)
	}
	boom := errors.New("boom")
	err := e.db.Tx(t.Context(), "rollback", func(tx *sqlitedb.Tx) error {
		if _, err := e.rec.Record(t.Context(), tx, ch("rolled-back")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	e.record(t, ch("committed"))
	f := s.nextEvent()
	if f.Event != "change" || f.ID != "1" {
		t.Fatalf("got %+v, want the committed change as seq 1", f)
	}
	if want := `"id":"committed"`; !strings.Contains(f.Data, want) {
		t.Fatalf("data %s lacks %s", f.Data, want)
	}
}

func TestFilter(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.record(t,
		changefeed.Change{Scope: "a", Type: "doc", ID: "1", Action: "created"},
		changefeed.Change{Scope: "b", Type: "doc", ID: "2", Action: "created"},
		changefeed.Change{Scope: "a", Type: "doc", ID: "3", Action: "created"},
	)
	type ctxKey struct{}
	filter := changefeed.WithFilter(func(ctx context.Context, c changefeed.Change) bool {
		return c.Scope == ctx.Value(ctxKey{})
	})
	h := e.handler(filter, changefeed.WithFilter(nil))
	// The filter sees the request context set by middleware.
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, "a")))
	})
	s := connect(t, wrapped, "", nil)
	for _, id := range []string{"1", "3"} {
		if f := s.nextEvent(); f.Event != "change" || f.ID != id {
			t.Fatalf("got %+v, want change %s", f, id)
		}
	}
	// Live changes are filtered too.
	e.record(t,
		changefeed.Change{Scope: "b", Type: "doc", ID: "4", Action: "created"},
		changefeed.Change{Scope: "a", Type: "doc", ID: "5", Action: "created"},
	)
	if f := s.nextEvent(); f.ID != "5" {
		t.Fatalf("got %+v, want change 5", f)
	}
}

func TestBadPosition(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, query string
		header      map[string]string
		status      int
	}{
		{"not a number", "after=x", nil, http.StatusBadRequest},
		{"negative", "after=-1", nil, http.StatusBadRequest},
		{"bad header", "", map[string]string{"Last-Event-ID": "abc"}, http.StatusBadRequest},
		{"fine", "after=0", nil, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := connect(t, e.handler(), tt.query, tt.header)
			if s.resp.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d", s.resp.StatusCode, tt.status)
			}
		})
	}
}

func TestHeadersAndNilBus(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.record(t, ch("1"))
	h := changefeed.Handler(e.db.Read(), nil, changefeed.WithBatch(0), changefeed.WithStreamClock(nil))
	s := connect(t, h, "", nil)
	if ct := s.resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if f := s.nextEvent(); f.ID != "1" {
		t.Fatalf("got %+v", f)
	}
}

// noFlush hides the Flush method of the underlying writer.
type noFlush struct{ http.ResponseWriter }

func TestNoFlushEndsQuietly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	e.handler().ServeHTTP(noFlush{rec}, req) // returns instead of blocking
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestDatabaseFailureEndsStream(t *testing.T) {
	t.Parallel()
	db := openBare(t) // no table: the first read fails
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	changefeed.Handler(db.Read(), nil).ServeHTTP(rec, req) // returns
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestHeartbeat(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	fake := clock.NewFake(time.Unix(0, 0))
	s := connect(t, e.handler(changefeed.WithHeartbeat(10*time.Second), changefeed.WithStreamClock(fake)), "live=1", nil)
	if f := s.nextEvent(); f.Event != "position" {
		t.Fatalf("got %+v", f)
	}
	if err := fake.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	fake.Advance(10 * time.Second)
	if f := s.next(); f.Comment != "heartbeat" {
		t.Fatalf("got %+v", f)
	}
}

func TestGuardEndsStream(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	signal := make(chan struct{}, 1)
	allowed := make(chan error, 1)
	h := e.handler(changefeed.WithGuard(func(*http.Request) sse.Guard {
		return sse.Guard{Signal: signal, Check: func(context.Context) error { return <-allowed }}
	}), changefeed.WithGuard(nil))

	s := connect(t, h, "live=1", nil)
	if f := s.nextEvent(); f.Event != "position" {
		t.Fatalf("got %+v", f)
	}
	allowed <- nil // still authorized
	signal <- struct{}{}
	e.record(t, ch("1"))
	if f := s.nextEvent(); f.Event != "change" {
		t.Fatalf("got %+v", f)
	}
	allowed <- fmt.Errorf("revoked: %w", sse.ErrUnauthenticated)
	signal <- struct{}{}
	if f := s.nextEvent(); f.Event != sse.EndEvent || f.Data != `{"reason":"unauthenticated"}` {
		t.Fatalf("got %+v", f)
	}
	if s.sc.Scan() {
		t.Fatalf("stream continued: %q", s.sc.Text())
	}
}

func TestConcurrentWriters(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := connect(t, e.handler(), "live=1", nil)
	s.nextEvent()
	const writers, each = 4, 5
	done := make(chan struct{})
	for w := range writers {
		go func() {
			defer func() { done <- struct{}{} }()
			for i := range each {
				err := e.db.Tx(t.Context(), "w", func(tx *sqlitedb.Tx) error {
					_, err := e.rec.Record(t.Context(), tx, ch(fmt.Sprintf("%d-%d", w, i)))
					return err
				})
				if err != nil {
					t.Error(err)
				}
			}
		}()
	}
	var last int64
	for range writers * each {
		f := s.nextEvent()
		seq, err := strconv.ParseInt(f.ID, 10, 64)
		if err != nil || seq != last+1 {
			t.Fatalf("seq %q after %d: events must be gap-free and ordered", f.ID, last)
		}
		last = seq
	}
	for range writers {
		<-done
	}
}

func TestPollEveryPicksUpForeignWrites(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	fake := clock.NewFake(time.UnixMilli(1_000_000))
	const every = 5 * time.Second
	// nil bus: nothing but the poll can wake the stream.
	h := changefeed.Handler(e.db.Read(), nil,
		changefeed.WithStreamClock(fake), changefeed.WithHeartbeat(0), changefeed.WithPollEvery(every))
	s := connect(t, h, "live=1", nil)
	if f := s.nextEvent(); f.Event != "position" {
		t.Fatalf("got %+v, want position", f)
	}
	// Rows written behind the recorder's back, as another process would.
	insert := func(id string) {
		t.Helper()
		_, err := e.db.Write().ExecContext(t.Context(),
			"INSERT INTO changes (at, type, id, action) VALUES (1, 'doc', ?, 'created')", id)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"a", "b"} {
		insert(id)
		if err := fake.AwaitWaiters(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		fake.Advance(every)
		if f := s.nextEvent(); f.Event != "change" || !strings.Contains(f.Data, `"id":"`+id+`"`) {
			t.Fatalf("got %+v, want change %s", f, id)
		}
	}
}

func TestPollDisabledByDefault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	fake := clock.NewFake(time.UnixMilli(0))
	s := connect(t, e.handler(changefeed.WithStreamClock(fake), changefeed.WithHeartbeat(0), changefeed.WithPollEvery(0)), "live=1", nil)
	if f := s.nextEvent(); f.Event != "position" {
		t.Fatalf("got %+v", f)
	}
	e.record(t, ch("1")) // the bus still wakes the stream
	if f := s.nextEvent(); f.Event != "change" {
		t.Fatalf("got %+v", f)
	}
	if n := fake.Waiters(); n != 0 {
		t.Fatalf("waiters = %d, want no timer without WithPollEvery", n)
	}
}

func TestHandlerCustomTable(t *testing.T) {
	t.Parallel()
	db := openBare(t)
	tbl := changefeed.Table("feed_a")
	if err := tbl.Install(t.Context(), db.Write()); err != nil {
		t.Fatal(err)
	}
	rec := changefeed.NewRecorder(nil, changefeed.WithTable("feed_a"))
	err := db.Tx(t.Context(), "r", func(tx *sqlitedb.Tx) error {
		_, err := rec.Record(t.Context(), tx, ch("x"))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	h := changefeed.Handler(db.Read(), nil, changefeed.WithStreamTable("feed_a"))
	if f := connect(t, h, "", nil).nextEvent(); f.Event != "change" || f.ID != "1" {
		t.Fatalf("got %+v", f)
	}
}

func TestHandlerInvalidTable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rr := httptest.NewRecorder()
	h := e.handler(changefeed.WithStreamTable("bad name"))
	h.ServeHTTP(rr, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rr.Code)
	}
}
