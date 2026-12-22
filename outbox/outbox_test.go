package outbox_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite" // registers the "sqlite" driver sqlitedb opens

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
	"github.com/aurimasniekis/go-x/ulid"
)

func validID(s string) bool { return ulid.ValidPrefixed(outbox.IDPrefix, s) }

var epoch = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// fakePub records published messages; fail decides the error per message.
type fakePub struct {
	mu   sync.Mutex
	got  []outbox.Message
	fail func(m outbox.Message) error
	seen chan outbox.Message
}

func (p *fakePub) Publish(_ context.Context, m outbox.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		if err := p.fail(m); err != nil {
			return err
		}
	}
	p.got = append(p.got, m)
	if p.seen != nil {
		p.seen <- m
	}
	return nil
}

func (p *fakePub) ids() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, m := range p.got {
		out = append(out, m.ID)
	}
	return out
}

type env struct {
	db  *sqlitedb.DB
	clk *clock.Fake
	pub *fakePub
}

func newEnv(t *testing.T) *env {
	t.Helper()
	clk := clock.NewFake(epoch)
	db := sqlitetest.Open(t, sqlitetest.With(sqlitedb.WithClock(clk.Now)))
	if _, err := db.Write().ExecContext(t.Context(), outbox.Schema); err != nil {
		t.Fatal(err)
	}
	return &env{db: db, clk: clk, pub: &fakePub{}}
}

func (e *env) relay(t *testing.T, opts ...outbox.RelayOption) *outbox.Relay {
	t.Helper()
	opts = append([]outbox.RelayOption{outbox.WithClock(e.clk), outbox.WithRand(func() float64 { return 0.5 })}, opts...)
	r, err := outbox.NewRelay(e.db.Write(), e.pub, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (e *env) enqueue(t *testing.T, ms ...outbox.Message) {
	t.Helper()
	err := e.db.Tx(t.Context(), "enqueue", func(tx *sqlitedb.Tx) error {
		for _, m := range ms {
			if _, err := outbox.Enqueue(t.Context(), tx, m); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func msg(id string) outbox.Message {
	return outbox.Message{ID: id, Subject: "events." + id, Type: "t", Payload: []byte(id)}
}

func TestRolledBackEnqueuePublishesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t)
	boom := errors.New("business failure")
	err := e.db.Tx(t.Context(), "rollback", func(tx *sqlitedb.Tx) error {
		if _, err := outbox.Enqueue(t.Context(), tx, msg("a"), outbox.WithRelay(r)); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx = %v, want %v", err, boom)
	}
	pub, failed, err := r.Once(t.Context())
	if pub != 0 || failed != 0 || err != nil {
		t.Fatalf("Once = %d, %d, %v; want nothing", pub, failed, err)
	}
	st, err := r.Status(t.Context())
	if err != nil || st.Pending != 0 {
		t.Fatalf("Status = %+v, %v; want no pending rows", st, err)
	}
}

func TestEnqueueAndPublish(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t)
	var id string
	err := e.db.Tx(t.Context(), "enq", func(tx *sqlitedb.Tx) error {
		var err error
		id, err = outbox.Enqueue(t.Context(), tx, outbox.Message{
			Subject: "orders.created", Type: "order", Headers: map[string]string{"k": "v"}, Payload: []byte("body"),
		})
		return err
	})
	if err != nil || id == "" {
		t.Fatalf("Enqueue = %q, %v", id, err)
	}
	pub, failed, err := r.Once(t.Context())
	if pub != 1 || failed != 0 || err != nil {
		t.Fatalf("Once = %d, %d, %v", pub, failed, err)
	}
	got := e.pub.got[0]
	if got.ID != id || got.Subject != "orders.created" || got.Type != "order" || got.Headers["k"] != "v" || string(got.Payload) != "body" {
		t.Fatalf("published %+v", got)
	}
	// A published row is not published again.
	if pub, _, _ := r.Once(t.Context()); pub != 0 {
		t.Fatalf("second Once published %d", pub)
	}
	st, err := r.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.Published != 1 || st.Pending != 0 || st.PublishedSinceStart != 1 || !st.LastPublishedAt.Equal(epoch) {
		t.Fatalf("Status = %+v", st)
	}
}

func TestEnqueueErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.enqueue(t, msg("dup"))
	tests := []struct {
		name string
		q    outbox.Querier
		m    outbox.Message
		want error
	}{
		{"nil querier", nil, msg("x"), outbox.ErrInvalid},
		{"empty subject", e.db.Write(), outbox.Message{ID: "x"}, outbox.ErrInvalid},
		{"duplicate id", e.db.Write(), msg("dup"), outbox.ErrDuplicate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := outbox.Enqueue(t.Context(), tt.q, tt.m); !errors.Is(err, tt.want) {
				t.Fatalf("Enqueue = %v, want %v", err, tt.want)
			}
		})
	}
	t.Run("database error", func(t *testing.T) {
		t.Parallel()
		db := sqlitetest.Open(t) // no schema
		if _, err := outbox.Enqueue(t.Context(), db.Write(), msg("x")); err == nil {
			t.Fatal("want error without a table")
		}
	})
	t.Run("plain sql.DB uses wall clock", func(t *testing.T) {
		t.Parallel()
		id, err := outbox.Enqueue(t.Context(), e.db.Write(), outbox.Message{Subject: "s"})
		if err != nil || !validID(id) {
			t.Fatalf("Enqueue = %q, %v", id, err)
		}
	})
}

func TestNewRelayValidation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		name string
		db   *sql.DB
		pub  outbox.Publisher
		opts []outbox.RelayOption
		ok   bool
	}{
		{"defaults", e.db.Write(), e.pub, nil, true},
		{"nil options ignored", e.db.Write(), e.pub, []outbox.RelayOption{nil, outbox.WithClock(nil), outbox.WithLogger(nil)}, true},
		{"nil db", nil, e.pub, nil, false},
		{"nil publisher", e.db.Write(), nil, nil, false},
		{"zero attempts", e.db.Write(), e.pub, []outbox.RelayOption{outbox.WithMaxAttempts(0)}, false},
		{"zero age", e.db.Write(), e.pub, []outbox.RelayOption{outbox.WithMaxAge(0)}, false},
		{"zero batch", e.db.Write(), e.pub, []outbox.RelayOption{outbox.WithBatch(0)}, false},
		{"zero timeout", e.db.Write(), e.pub, []outbox.RelayOption{outbox.WithTimeout(0)}, false},
		{"bad policy", e.db.Write(), e.pub, []outbox.RelayOption{outbox.WithPolicy(backoff.Policy{Jitter: 2})}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var pub outbox.Publisher
			if tt.pub != nil {
				pub = tt.pub
			}
			_, err := outbox.NewRelay(tt.db, pub, tt.opts...)
			if tt.ok != (err == nil) || (!tt.ok && !errors.Is(err, outbox.ErrInvalidOption)) {
				t.Fatalf("NewRelay = %v, ok=%v", err, tt.ok)
			}
		})
	}
}

func TestRetryBackoffAndOrdering(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t, outbox.WithPolicy(backoff.Policy{Base: 10 * time.Second, Max: time.Minute, Factor: 2}))
	e.enqueue(t, msg("1"), msg("2"), msg("3"))
	broken := true
	e.pub.fail = func(m outbox.Message) error {
		if m.ID == "2" && broken {
			return errors.New("down")
		}
		return nil
	}

	pub, failed, err := r.Once(t.Context())
	if pub != 1 || failed != 1 || err != nil {
		t.Fatalf("round 1 = %d, %d, %v; want 1 published then the failure ends the round", pub, failed, err)
	}
	if got := e.pub.ids(); !slices.Equal(got, []string{"1"}) {
		t.Fatalf("published %v, want [1]; 3 must not overtake 2", got)
	}
	// 2 backs off 10s and holds 3 back, although 3 is due.
	pub, failed, _ = r.Once(t.Context())
	if pub != 0 || failed != 0 || !slices.Equal(e.pub.ids(), []string{"1"}) {
		t.Fatalf("round 2 = %d, %d, %v; 3 must wait for 2", pub, failed, e.pub.ids())
	}
	e.clk.Advance(9 * time.Second)
	if pub, _, _ := r.Once(t.Context()); pub != 0 {
		t.Fatalf("published before the backoff elapsed")
	}
	broken = false
	e.clk.Advance(time.Second)
	if pub, _, _ := r.Once(t.Context()); pub != 2 || !slices.Equal(e.pub.ids(), []string{"1", "2", "3"}) {
		t.Fatalf("after the backoff published %d: %v, want 2 then 3", pub, e.pub.ids())
	}
	st, err := r.Status(t.Context())
	if err != nil || st.Pending != 0 || st.Published != 3 || st.FailedSinceStart != 1 || st.LastError != "down" {
		t.Fatalf("Status = %+v, %v", st, err)
	}
}

func TestDeadLetter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		opts  []outbox.RelayOption
		tries int
		step  time.Duration
		want  int64 // dead rows after the tries
	}{
		{"attempts", []outbox.RelayOption{outbox.WithMaxAttempts(3)}, 3, time.Minute, 1},
		{"attempts not yet", []outbox.RelayOption{outbox.WithMaxAttempts(3)}, 2, time.Minute, 0},
		{"age", []outbox.RelayOption{outbox.WithMaxAge(time.Hour)}, 2, time.Hour, 1},
		{"age not yet", []outbox.RelayOption{outbox.WithMaxAge(time.Hour)}, 2, 10 * time.Minute, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.pub.fail = func(outbox.Message) error { return errors.New("nope") }
			opts := append([]outbox.RelayOption{outbox.WithPolicy(backoff.Policy{Base: time.Second, Max: time.Second})}, tt.opts...)
			r := e.relay(t, opts...)
			e.enqueue(t, msg("a"))
			for range tt.tries {
				if _, failed, err := r.Once(t.Context()); failed != 1 || err != nil {
					t.Fatalf("Once = %d, %v", failed, err)
				}
				e.clk.Advance(tt.step)
			}
			st, err := r.Status(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if st.Dead != tt.want || st.Pending != 1-tt.want || st.Retrying != 1-tt.want {
				t.Fatalf("Status = %+v", st)
			}
			if len(st.RecentFailures) != 1 || st.RecentFailures[0].LastError != "nope" || st.RecentFailures[0].Attempts != tt.tries {
				t.Fatalf("RecentFailures = %+v", st.RecentFailures)
			}
			if dead := !st.RecentFailures[0].DeadAt.IsZero(); dead != (tt.want == 1) {
				t.Fatalf("DeadAt = %v", st.RecentFailures[0].DeadAt)
			}
			// A dead row is never tried again.
			e.clk.Advance(24 * time.Hour)
			n := len(e.pub.ids())
			if tt.want == 1 {
				if _, failed, _ := r.Once(t.Context()); failed != 0 || n != len(e.pub.ids()) {
					t.Fatal("dead row was retried")
				}
			}
		})
	}
}

func TestPermanentErrorDeadLettersAtOnce(t *testing.T) {
	t.Parallel()
	bad := errors.New("bad subject")
	tests := []struct {
		name string
		err  error
	}{
		{"permanent", backoff.Permanent(bad)},
		{"wrapped permanent", fmt.Errorf("publish: %w", backoff.Permanent(bad))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.pub.fail = func(m outbox.Message) error {
				if m.ID == "poison" {
					return tt.err
				}
				return nil
			}
			r := e.relay(t)
			e.enqueue(t, msg("poison"), msg("behind"))
			// The clock never moves: no backoff stands between the two rounds.
			for i, want := range [][2]int{{0, 1}, {1, 0}} {
				pub, failed, err := r.Once(t.Context())
				if pub != want[0] || failed != want[1] || err != nil {
					t.Fatalf("round %d = %d, %d, %v", i, pub, failed, err)
				}
			}
			if got := e.pub.ids(); !slices.Equal(got, []string{"behind"}) {
				t.Fatalf("published %v", got)
			}
			st, err := r.Status(t.Context())
			if err != nil || st.Dead != 1 || st.Pending != 0 || st.Retrying != 0 {
				t.Fatalf("Status = %+v, %v", st, err)
			}
			page, err := r.ListDead(t.Context(), outbox.ListDeadOptions{})
			if err != nil || len(page.Messages) != 1 {
				t.Fatalf("ListDead = %+v, %v", page, err)
			}
			m := page.Messages[0]
			if m.ID != "poison" || m.Attempts != 1 || m.LastError != tt.err.Error() || !m.DeadAt.Equal(epoch) {
				t.Fatalf("dead message = %+v", m)
			}
		})
	}
}

func TestRunGoesOnAfterPermanentError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.seen = make(chan outbox.Message, 1)
	e.pub.fail = func(m outbox.Message) error {
		if m.ID == "poison" {
			return backoff.Permanent(errors.New("too large"))
		}
		return nil
	}
	r := e.relay(t)
	e.enqueue(t, msg("poison"), msg("behind"))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	// The clock never moves and nobody kicks.
	if m := waitFor(t, e.pub.seen); m.ID != "behind" {
		t.Fatalf("published %q", m.ID)
	}
	cancel()
	if err := waitFor(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
}

func TestDeadMessageStopsBlocking(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.fail = func(m outbox.Message) error {
		if m.ID == "stuck" {
			return errors.New("poison")
		}
		return nil
	}
	r := e.relay(t, outbox.WithMaxAttempts(2), outbox.WithPolicy(backoff.Policy{Base: time.Second, Max: time.Second}))
	e.enqueue(t, msg("stuck"), msg("behind"))
	// The stuck message ends the round every time it is due, so "behind" waits.
	for i, wantPub := range []int{0, 0, 1} {
		pub, failed, err := r.Once(t.Context())
		if pub != wantPub || failed != min(1, 2-i) || err != nil {
			t.Fatalf("round %d = %d, %d, %v", i, pub, failed, err)
		}
		e.clk.Advance(time.Second)
	}
	if got := e.pub.ids(); !slices.Equal(got, []string{"behind"}) {
		t.Fatalf("published %v", got)
	}
	st, _ := r.Status(t.Context())
	if st.Dead != 1 || st.Pending != 0 {
		t.Fatalf("Status = %+v", st)
	}
}

func TestRequeue(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	broken := true
	e.pub.fail = func(outbox.Message) error {
		if broken {
			return errors.New("down")
		}
		return nil
	}
	r := e.relay(t, outbox.WithMaxAttempts(1))
	e.enqueue(t, msg("a"), msg("b"))
	for range 2 {
		if _, failed, _ := r.Once(t.Context()); failed != 1 {
			t.Fatal("want a failure")
		}
	}
	if err := r.Requeue(t.Context(), "nope"); !errors.Is(err, outbox.ErrNotFound) {
		t.Fatalf("Requeue = %v, want ErrNotFound", err)
	}
	if err := r.Requeue(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	if err := r.Requeue(t.Context(), "a"); !errors.Is(err, outbox.ErrNotFound) {
		t.Fatalf("second Requeue = %v, want ErrNotFound (no longer dead)", err)
	}
	n, err := r.RequeueDead(t.Context())
	if err != nil || n != 1 {
		t.Fatalf("RequeueDead = %d, %v; want b", n, err)
	}
	broken = false
	if pub, _, _ := r.Once(t.Context()); pub != 2 {
		t.Fatalf("published %d, want both requeued messages", pub)
	}
	st, _ := r.Status(t.Context())
	if st.Dead != 0 || st.Published != 2 {
		t.Fatalf("Status = %+v", st)
	}
}

// publishFunc adapts a function to outbox.Publisher.
type publishFunc func(context.Context, outbox.Message) error

func (f publishFunc) Publish(ctx context.Context, m outbox.Message) error { return f(ctx, m) }

// Two relays on one table are not supported: rows are not claimed, so a
// second relay that reads the row before the first has marked it publishes
// it again. This pins the behavior the docs warn about.
func TestTwoRelaysPublishTwice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.enqueue(t, msg("a"))
	var r2 *outbox.Relay
	count := 0
	pub := publishFunc(func(ctx context.Context, m outbox.Message) error {
		count++
		if count == 1 {
			_, _, _ = r2.Once(ctx) // the second relay reads the row still pending
		}
		return nil
	})
	opts := []outbox.RelayOption{outbox.WithClock(e.clk)}
	r1, err := outbox.NewRelay(e.db.Write(), pub, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if r2, err = outbox.NewRelay(e.db.Write(), pub, opts...); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r1.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("published %d times, want 2 (duplicate delivery with two relays)", count)
	}
}

func TestPanickingPublisherIsAFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.fail = func(outbox.Message) error { panic("kaboom") }
	r := e.relay(t)
	e.enqueue(t, msg("a"))
	_, failed, err := r.Once(t.Context())
	if failed != 1 || err != nil {
		t.Fatalf("Once = %d, %v", failed, err)
	}
	st, _ := r.Status(t.Context())
	if st.LastError == "" || st.Retrying != 1 {
		t.Fatalf("Status = %+v", st)
	}
}

func TestOnceCancelledLeavesRowPending(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t)
	e.enqueue(t, msg("a"))
	ctx, cancel := context.WithCancel(t.Context())
	e.pub.fail = func(outbox.Message) error { cancel(); return ctx.Err() }
	if _, _, err := r.Once(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Once = %v, want context.Canceled", err)
	}
	st, _ := r.Status(t.Context())
	if st.Pending != 1 || st.Retrying != 0 {
		t.Fatalf("Status = %+v; a canceled attempt must not count", st)
	}
}

func TestOnceDatabaseError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t)
	if _, err := e.db.Write().ExecContext(t.Context(), "DROP TABLE event_outbox"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Once(t.Context()); err == nil {
		t.Fatal("Once: want error")
	}
	if _, err := r.Status(t.Context()); err == nil {
		t.Fatal("Status: want error")
	}
	if _, err := r.Purge(t.Context(), time.Hour); err == nil {
		t.Fatal("Purge: want error")
	}
}

func TestStatusLagAndPurge(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t)
	e.enqueue(t, msg("old"))
	e.clk.Advance(time.Hour)
	e.enqueue(t, msg("new"))
	e.clk.Advance(time.Minute)
	st, err := r.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.Pending != 2 || st.Lag != time.Hour+time.Minute || !st.OldestPendingAt.Equal(epoch) {
		t.Fatalf("Status = %+v", st)
	}
	if _, _, err := r.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.enqueue(t, msg("pending"))
	e.clk.Advance(2 * time.Hour)
	// old and new were published two hours ago; pending is kept whatever its
	// age. Retention counts from publishing, not from enqueue.
	n, err := r.Purge(t.Context(), 3*time.Hour)
	if err != nil || n != 0 {
		t.Fatalf("Purge = %d, %v; want nothing: published only 2h ago", n, err)
	}
	n, err = r.Purge(t.Context(), time.Hour)
	if err != nil || n != 2 {
		t.Fatalf("Purge = %d, %v; want both published rows", n, err)
	}
	st, _ = r.Status(t.Context())
	if st.Pending != 1 || st.Published != 0 {
		t.Fatalf("Status = %+v", st)
	}
}

func TestBatchLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t, outbox.WithBatch(2))
	e.enqueue(t, msg("1"), msg("2"), msg("3"))
	if pub, _, _ := r.Once(t.Context()); pub != 2 {
		t.Fatalf("published %d, want 2", pub)
	}
	if pub, _, _ := r.Once(t.Context()); pub != 1 {
		t.Fatalf("published %d, want 1", pub)
	}
}

func TestKickNilRelay(t *testing.T) {
	t.Parallel()
	var r *outbox.Relay
	r.Kick() // must not panic
}

// waitFor receives from ch or fails the test when the context ends.
func waitFor[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-t.Context().Done():
		t.Fatal("test context ended while waiting")
		panic("unreachable")
	}
}

func TestRunWakesOnKickWithoutPolling(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.seen = make(chan outbox.Message, 10)
	r := e.relay(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	// The relay drains the empty table, then sleeps on its timer and the kick channel.
	if err := e.clk.AwaitWaiters(ctx, 1); err != nil {
		t.Fatal(err)
	}
	// The clock never moves; only the commit hook can wake it.
	err := e.db.Tx(ctx, "enq", func(tx *sqlitedb.Tx) error {
		_, err := outbox.Enqueue(ctx, tx, msg("a"), outbox.WithRelay(r))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if m := waitFor(t, e.pub.seen); m.ID != "a" {
		t.Fatalf("published %q", m.ID)
	}
	cancel()
	if err := waitFor(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
}

func TestRunRetriesWhenTimerFires(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.seen = make(chan outbox.Message, 10)
	attempts := 0
	e.pub.fail = func(outbox.Message) error {
		if attempts++; attempts == 1 {
			return errors.New("first fails")
		}
		return nil
	}
	r := e.relay(t, outbox.WithPolicy(backoff.Policy{Base: 30 * time.Second, Max: time.Minute}))
	e.enqueue(t, msg("a"))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	if err := e.clk.AwaitWaiters(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := len(e.pub.seen); got != 0 {
		t.Fatalf("published %d before the retry fell due", got)
	}
	e.clk.Advance(30 * time.Second)
	if m := waitFor(t, e.pub.seen); m.ID != "a" {
		t.Fatalf("published %q", m.ID)
	}
	cancel()
	_ = waitFor(t, done)
}

func TestRunDrainsMoreThanOneBatch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.seen = make(chan outbox.Message, 10)
	r := e.relay(t, outbox.WithBatch(2))
	e.enqueue(t, msg("1"), msg("2"), msg("3"), msg("4"), msg("5"))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	var got []string
	for range 5 {
		got = append(got, waitFor(t, e.pub.seen).ID)
	}
	if !slices.Equal(got, []string{"1", "2", "3", "4", "5"}) {
		t.Fatalf("published %v", got)
	}
	cancel()
	_ = waitFor(t, done)
}

func TestRunSurvivesDatabaseErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.seen = make(chan outbox.Message, 10)
	r := e.relay(t)
	if _, err := e.db.Write().ExecContext(t.Context(), "ALTER TABLE event_outbox RENAME TO parked"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	if err := e.clk.AwaitWaiters(ctx, 1); err != nil { // sleeping after the failed round
		t.Fatal(err)
	}
	if _, err := e.db.Write().ExecContext(ctx, "ALTER TABLE parked RENAME TO event_outbox"); err != nil {
		t.Fatal(err)
	}
	e.enqueue(t, msg("a"))
	e.clk.Advance(time.Minute)
	if m := waitFor(t, e.pub.seen); m.ID != "a" {
		t.Fatalf("published %q", m.ID)
	}
	cancel()
	_ = waitFor(t, done)
}

func TestSchemaIsIdempotent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if _, err := e.db.Write().ExecContext(t.Context(), outbox.Schema); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			e.enqueue(t, msg(fmt.Sprintf("m%d", i)))
			r.Kick()
			_, _ = r.Status(t.Context())
		})
	}
	wg.Wait()
	for {
		pub, _, err := r.Once(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if pub == 0 {
			break
		}
	}
	if got := len(e.pub.ids()); got != 8 {
		t.Fatalf("published %d, want 8", got)
	}
}

// countingPub fails every publish and signals each attempt.
type countingPub struct {
	mu       sync.Mutex
	attempts int
	signal   chan int
}

func (p *countingPub) Publish(context.Context, outbox.Message) error {
	p.mu.Lock()
	p.attempts++
	n := p.attempts
	p.mu.Unlock()
	p.signal <- n
	return errors.New("destination down")
}

func (p *countingPub) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts
}

func TestRunOutageTriesOneRowPerBackoff(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	pub := &countingPub{signal: make(chan int, 100)}
	r, err := outbox.NewRelay(e.db.Write(), pub, outbox.WithClock(e.clk), outbox.WithRand(func() float64 { return 0.5 }),
		outbox.WithPolicy(backoff.Policy{Base: time.Minute, Max: time.Minute}))
	if err != nil {
		t.Fatal(err)
	}
	e.enqueue(t, msg("1"), msg("2"), msg("3"), msg("4"), msg("5"))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	if n := waitFor(t, pub.signal); n != 1 {
		t.Fatalf("attempt %d", n)
	}
	if err := e.clk.AwaitWaiters(ctx, 1); err != nil { // sleeping until the retry
		t.Fatal(err)
	}
	// A kick wakes Run, but the failed row still holds the others back.
	r.Kick()
	if err := e.clk.AwaitWaiters(ctx, 2); err != nil { // a new timer: the round after the kick is over
		t.Fatal(err)
	}
	if n := pub.count(); n != 1 {
		t.Fatalf("%d publish attempts before the backoff elapsed, want 1", n)
	}
	e.clk.Advance(time.Minute)
	if n := waitFor(t, pub.signal); n != 2 {
		t.Fatalf("attempt %d, want the retry of the same row", n)
	}
	cancel()
	_ = waitFor(t, done)
	if st, _ := r.Status(t.Context()); st.Pending != 5 || st.Retrying != 1 {
		t.Fatalf("Status = %+v; only the head row may have been tried", st)
	}
}

// A second relay that already published the row must not see it dead-lettered
// or rescheduled by this relay's failure.
func TestFailureDoesNotUndoPublishedRow(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []outbox.RelayOption
	}{
		{"retry", nil},
		{"dead letter", []outbox.RelayOption{outbox.WithMaxAttempts(1)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.enqueue(t, msg("a"))
			pub := publishFunc(func(ctx context.Context, m outbox.Message) error {
				// The other relay publishes and records the row meanwhile.
				_, err := e.db.Write().ExecContext(ctx, "UPDATE event_outbox SET published_at = ? WHERE id = ?", e.clk.Now().UnixMilli(), m.ID)
				if err != nil {
					t.Error(err)
				}
				return errors.New("lost the race")
			})
			r, err := outbox.NewRelay(e.db.Write(), pub, append([]outbox.RelayOption{outbox.WithClock(e.clk)}, tt.opts...)...)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := r.Once(t.Context()); err != nil {
				t.Fatal(err)
			}
			st, _ := r.Status(t.Context())
			if st.Published != 1 || st.Dead != 0 || st.Pending != 0 {
				t.Fatalf("Status = %+v; want published only", st)
			}
			if err := r.Requeue(t.Context(), "a"); !errors.Is(err, outbox.ErrNotFound) {
				t.Fatalf("Requeue = %v, want ErrNotFound", err)
			}
		})
	}
}

func TestPublishedThenCancelledIsRecorded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.enqueue(t, msg("a"), msg("b"))
	ctx, cancel := context.WithCancel(t.Context())
	e.pub.fail = func(outbox.Message) error { cancel(); return nil } // delivered, then shutdown
	r := e.relay(t)
	pub, _, err := r.Once(ctx)
	if !errors.Is(err, context.Canceled) || pub != 1 {
		t.Fatalf("Once = %d, %v; want 1 and context.Canceled", pub, err)
	}
	st, _ := r.Status(t.Context())
	if st.Published != 1 || st.Pending != 1 {
		t.Fatalf("Status = %+v; the delivered row must be recorded, the next not tried", st)
	}
}

func TestPurgeCountsFromSettling(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.fail = func(outbox.Message) error { return errors.New("nope") }
	r := e.relay(t, outbox.WithMaxAge(time.Hour))
	e.enqueue(t, msg("a"))
	e.clk.Advance(time.Hour)
	if _, failed, err := r.Once(t.Context()); failed != 1 || err != nil {
		t.Fatalf("Once = %d, %v", failed, err)
	}
	if n, err := r.Purge(t.Context(), 30*time.Minute); err != nil || n != 0 {
		t.Fatalf("Purge = %d, %v; a row dead-lettered just now must be kept", n, err)
	}
	e.clk.Advance(31 * time.Minute)
	if n, err := r.Purge(t.Context(), 30*time.Minute); err != nil || n != 1 {
		t.Fatalf("Purge = %d, %v; want the dead row", n, err)
	}
}

func TestUndecodableHeadersDeadLetterTheRow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.enqueue(t, msg("bad"), msg("good"))
	if _, err := e.db.Write().ExecContext(t.Context(), "UPDATE event_outbox SET headers = 'not json' WHERE id = 'bad'"); err != nil {
		t.Fatal(err)
	}
	r := e.relay(t)
	pub, failed, err := r.Once(t.Context())
	if pub != 1 || failed != 1 || err != nil {
		t.Fatalf("Once = %d, %d, %v; want the bad row dead and the good one published", pub, failed, err)
	}
	st, _ := r.Status(t.Context())
	if st.Dead != 1 || st.Published != 1 || len(st.RecentFailures) != 1 || st.RecentFailures[0].ID != "bad" {
		t.Fatalf("Status = %+v", st)
	}
	if got := e.pub.ids(); !slices.Equal(got, []string{"good"}) {
		t.Fatalf("published %v", got)
	}
}

func TestLastErrorIsTruncatedOnRuneBoundary(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	long := strings.Repeat("a", 499) + "é" + "tail" // é straddles byte 500
	e.pub.fail = func(outbox.Message) error { return errors.New(long) }
	r := e.relay(t)
	e.enqueue(t, msg("a"))
	if _, _, err := r.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	st, _ := r.Status(t.Context())
	got := st.RecentFailures[0].LastError
	if !utf8.ValidString(got) || len(got) > 500 || !utf8.ValidString(st.LastError) {
		t.Fatalf("last error %d bytes, valid=%v", len(got), utf8.ValidString(got))
	}
}
