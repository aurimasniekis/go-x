package outbox_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

func (e *env) giveUp(t *testing.T, r *outbox.Relay, id, reason string) error {
	t.Helper()
	return e.db.Tx(t.Context(), "give-up", func(tx *sqlitedb.Tx) error {
		return r.GiveUp(t.Context(), tx, id, reason)
	})
}

// dead returns the dead messages by ID.
func dead(t *testing.T, r *outbox.Relay) map[string]outbox.Failure {
	t.Helper()
	p, err := r.ListDead(t.Context(), outbox.ListDeadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]outbox.Failure{}
	for i := range p.Messages {
		out[p.Messages[i].ID] = p.Messages[i]
	}
	return out
}

func once(t *testing.T, r *outbox.Relay, published, failed int) {
	t.Helper()
	p, f, err := r.Once(t.Context())
	if p != published || f != failed || err != nil {
		t.Fatalf("Once = %d, %d, %v; want %d, %d", p, f, err, published, failed)
	}
}

func TestGiveUpWhileSending(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]error{"published": nil, "failed": errors.New("refused")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			started, release := make(chan struct{}), make(chan error)
			pub := publishFunc(func(context.Context, outbox.Message) error {
				started <- struct{}{}
				return <-release
			})
			r, err := outbox.NewRelay(e.db.Write(), pub, outbox.WithClock(e.clk))
			if err != nil {
				t.Fatal(err)
			}
			e.enqueue(t, msg("a"))
			done := make(chan error, 1)
			go func() {
				_, _, err := r.Once(t.Context())
				done <- err
			}()
			waitFor(t, started)
			if err := e.giveUp(t, r, "a", ""); !errors.Is(err, outbox.ErrBeingSent) {
				t.Fatalf("GiveUp during the publish = %v, want ErrBeingSent", err)
			}
			release <- fail
			if err := waitFor(t, done); err != nil {
				t.Fatal(err)
			}
			err = e.giveUp(t, r, "a", "")
			st, serr := r.Status(t.Context())
			if serr != nil {
				t.Fatal(serr)
			}
			if fail == nil {
				if !errors.Is(err, outbox.ErrNotPending) || st.Published != 1 || st.Dead != 0 {
					t.Fatalf("GiveUp = %v, Status = %+v; want published and never dead", err, st)
				}
			} else if err != nil || st.GivenUp != 1 {
				t.Fatalf("GiveUp after the failure = %v, Status = %+v", err, st)
			}
		})
	}
}

func TestGiveUpInterruptedPublish(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	e.pub.fail = func(outbox.Message) error {
		cancel()
		return context.Canceled
	}
	r := e.relay(t)
	e.enqueue(t, msg("a"))
	if _, _, err := r.Once(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Once = %v", err)
	}
	if err := e.giveUp(t, r, "a", ""); err != nil {
		t.Fatalf("GiveUp after an interrupted publish = %v", err)
	}
}

// Given up between the read of the batch and the message's turn.
func TestGiveUpAfterBatchRead(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t, outbox.WithBatch(2))
	e.enqueue(t, msg("a"), msg("b"), msg("c"))
	outbox.SetBeforeClaim(r, func(id string) {
		if id == "a" {
			if err := e.giveUp(t, r, "a", "bad"); err != nil {
				t.Error(err)
			}
		}
	})
	once(t, r, 1, 0)
	once(t, r, 1, 0)
	if got := e.pub.ids(); !slices.Equal(got, []string{"b", "c"}) {
		t.Fatalf("published %v", got)
	}
}

// The transaction that gives the message up is still open at its turn.
func TestGiveUpOpenAtTurn(t *testing.T) {
	t.Parallel()
	boom := errors.New("roll back")
	for name, tc := range map[string]struct {
		end  error
		want []string
	}{
		"committed":   {nil, []string{"b"}},
		"rolled back": {boom, []string{"a", "b"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			r := e.relay(t)
			e.enqueue(t, msg("a"), msg("b"))
			written, turn, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			finished := make(chan error, 1)
			outbox.SetBeforeClaim(r, func(id string) {
				if id != "a" {
					return
				}
				go func() {
					finished <- e.db.Tx(t.Context(), "give-up", func(tx *sqlitedb.Tx) error {
						if err := r.GiveUp(t.Context(), tx, "a", ""); err != nil {
							return err
						}
						close(written)
						<-turn
						return tc.end
					})
				}()
				<-written
				close(turn) // the relay now needs the connection the transaction holds
			})
			go func() {
				_, _, err := r.Once(t.Context())
				done <- err
			}()
			if err := waitFor(t, done); err != nil {
				t.Fatal(err)
			}
			if err := waitFor(t, finished); !errors.Is(err, tc.end) {
				t.Fatal(err)
			}
			if got := e.pub.ids(); !slices.Equal(got, tc.want) {
				t.Fatalf("published %v, want %v", got, tc.want)
			}
		})
	}
}

// pool opens a handle with several connections on one file. Its busy timeout
// is zero, so a statement that needs the write lock fails at once while a
// transaction holds it, where a plain read would see the old row.
func pool(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "outbox.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(4)
	if err := outbox.Install(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestGiveUpSeveralConnections(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before the batch is read", "after the batch is read"} {
		for _, commit := range []bool{true, false} {
			name := when + ", rolled back"
			if commit {
				name = when + ", committed"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				db := pool(t)
				pub := &fakePub{}
				r, err := outbox.NewRelay(db, pub)
				if err != nil {
					t.Fatal(err)
				}
				for _, id := range []string{"a", "b"} {
					if _, err := outbox.Enqueue(ctx, db, msg(id)); err != nil {
						t.Fatal(err)
					}
				}
				var tx *sql.Tx
				giveUp := func() {
					var err error
					if tx, err = db.BeginTx(ctx, nil); err != nil {
						t.Error(err)
						return
					}
					if err := r.GiveUp(ctx, tx, "a", ""); err != nil {
						t.Error(err)
					}
				}
				if when == "before the batch is read" {
					giveUp()
				} else {
					outbox.SetBeforeClaim(r, func(id string) {
						if id == "a" && tx == nil {
							giveUp()
						}
					})
				}
				if p, f, err := r.Once(ctx); err == nil || p != 0 || f != 0 {
					t.Fatalf("Once during the transaction = %d, %d, %v; want a busy error", p, f, err)
				}
				want := []string{"a", "b"}
				if commit {
					want = []string{"b"}
					err = tx.Commit()
				} else {
					err = tx.Rollback()
				}
				if err != nil {
					t.Fatal(err)
				}
				once(t, r, len(want), 0)
				if got := pub.ids(); !slices.Equal(got, want) {
					t.Fatalf("published %v, want %v", got, want)
				}
			})
		}
	}
}

// blockingQuerier holds GiveUp before its statement runs.
type blockingQuerier struct {
	outbox.Querier
	entered, release chan struct{}
}

func (q blockingQuerier) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	q.entered <- struct{}{}
	<-q.release
	return q.Querier.ExecContext(ctx, query, args...)
}

// Without a transaction no lock covers the time between GiveUp's look at the
// relay and its write, so the relay waits for the call.
func TestGiveUpRunningAtTurn(t *testing.T) {
	t.Parallel()
	for _, canceled := range []bool{false, true} {
		name := "waits"
		if canceled {
			name = "canceled while waiting"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			r := e.relay(t)
			e.enqueue(t, msg("a"), msg("b"))
			q := blockingQuerier{e.db.Write(), make(chan struct{}), make(chan struct{})}
			gave := make(chan error, 1)
			go func() { gave <- r.GiveUp(t.Context(), q, "a", "") }()
			waitFor(t, q.entered)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			turn, done := make(chan struct{}, 2), make(chan error, 1)
			outbox.SetBeforeClaim(r, func(string) {
				if canceled {
					cancel()
				}
				turn <- struct{}{}
			})
			go func() {
				_, _, err := r.Once(ctx)
				done <- err
			}()
			waitFor(t, turn)
			if canceled {
				if err := waitFor(t, done); !errors.Is(err, context.Canceled) {
					t.Fatalf("Once = %v", err)
				}
				if got := e.pub.ids(); len(got) != 0 {
					t.Fatalf("published %v during GiveUp", got)
				}
			}
			close(q.release)
			if err := waitFor(t, gave); err != nil {
				t.Fatal(err)
			}
			if !canceled {
				if err := waitFor(t, done); err != nil {
					t.Fatal(err)
				}
				if got := e.pub.ids(); !slices.Equal(got, []string{"b"}) {
					t.Fatalf("published %v", got)
				}
			}
		})
	}
}

func TestGiveUpTwoCallers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t)
	e.enqueue(t, msg("a"), msg("b"))
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- e.giveUp(t, r, "a", "") }()
	}
	first, second := waitFor(t, errs), waitFor(t, errs)
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, outbox.ErrNotPending) {
		t.Fatalf("GiveUp twice = %v and %v", first, second)
	}
}

func TestGiveUpRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.fail = func(m outbox.Message) error {
		if m.ID == "dead" {
			return backoff.Permanent(errors.New("bad"))
		}
		return nil
	}
	r := e.relay(t, outbox.WithBatch(1))
	e.enqueue(t, msg("published"), msg("dead"), msg("first"), msg("second"))
	once(t, r, 1, 0)
	once(t, r, 0, 1)
	snapshot := func(t *testing.T) string {
		t.Helper()
		var s string
		err := e.db.Read().QueryRowContext(t.Context(), `SELECT group_concat(id || '|' || next_attempt_at || '|' || last_error || '|' || COALESCE(dead_at, ''), ';')
FROM (SELECT * FROM event_outbox ORDER BY rowid)`).Scan(&s)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := snapshot(t)
	for name, tc := range map[string]struct {
		id   string
		want error
	}{
		"not first":         {"second", outbox.ErrNotFirst},
		"already published": {"published", outbox.ErrNotPending},
		"already dead":      {"dead", outbox.ErrNotPending},
		"unknown":           {"nope", outbox.ErrNotPending},
	} {
		// The caller commits although GiveUp failed.
		var got error
		err := e.db.Tx(t.Context(), "give-up", func(tx *sqlitedb.Tx) error {
			got = r.GiveUp(t.Context(), tx, tc.id, "x")
			return nil
		})
		if err != nil || !errors.Is(got, tc.want) {
			t.Fatalf("%s: GiveUp = %v (Tx %v), want %v", name, got, err, tc.want)
		}
	}
	if err := r.GiveUp(t.Context(), nil, "first", ""); !errors.Is(err, outbox.ErrInvalid) {
		t.Fatalf("nil querier: %v", err)
	}
	if after := snapshot(t); after != before {
		t.Fatalf("rows changed:\n%s\n%s", before, after)
	}
}

func TestGiveUpDatabaseError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t, outbox.WithRelayTable("missing"))
	err := r.GiveUp(t.Context(), e.db.Write(), "a", "")
	if err == nil || errors.Is(err, outbox.ErrNotPending) {
		t.Fatalf("GiveUp = %v, want the database error", err)
	}
}

func TestGiveUpWakesAfterCommit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.seen = make(chan outbox.Message, 1)
	e.pub.fail = func(m outbox.Message) error {
		if m.ID == "a" {
			return errors.New("refused")
		}
		return nil
	}
	r := e.relay(t, outbox.WithPolicy(backoff.Policy{Base: time.Hour, Max: time.Hour}))
	e.enqueue(t, msg("a"), msg("b"))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	// a failed and the relay sleeps for its retry.
	if err := e.clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("audit failed")
	err := e.db.Tx(t.Context(), "give-up", func(tx *sqlitedb.Tx) error {
		if err := r.GiveUp(t.Context(), tx, "a", ""); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	st, err := r.Status(t.Context())
	if err != nil || st.Pending != 2 || st.Dead != 0 {
		t.Fatalf("after the rollback: %+v, %v", st, err)
	}
	if err := e.giveUp(t, r, "a", ""); err != nil {
		t.Fatal(err)
	}
	// The clock never moves and the test does not kick.
	if m := waitFor(t, e.pub.seen); m.ID != "b" {
		t.Fatalf("published %q", m.ID)
	}
	cancel()
	if err := waitFor(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
}

// A relay that is not running keeps a kick, so the test sees whether one came.
func TestGiveUpKicksOnlyAfterCommit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t)
	e.enqueue(t, msg("a"))
	boom := errors.New("roll back")
	err := e.db.Tx(t.Context(), "give-up", func(tx *sqlitedb.Tx) error {
		if err := r.GiveUp(t.Context(), tx, "a", ""); err != nil {
			return err
		}
		if outbox.Kicked(r) {
			t.Error("woken before the commit")
		}
		return boom
	})
	if !errors.Is(err, boom) || outbox.Kicked(r) {
		t.Fatalf("after the rollback: %v, woken or wrong error", err)
	}
	if err := e.giveUp(t, r, "a", ""); err != nil {
		t.Fatal(err)
	}
	if !outbox.Kicked(r) {
		t.Fatal("not woken after the commit")
	}
}

func TestGiveUpThenRestart(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.enqueue(t, msg("a"), msg("b"))
	// The writer handle has no AfterCommit, and the process stops before a Kick.
	if err := e.relay(t).GiveUp(t.Context(), e.db.Write(), "a", ""); err != nil {
		t.Fatal(err)
	}
	once(t, e.relay(t), 1, 0)
	if got := e.pub.ids(); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("published %v", got)
	}
}

func TestGivenUpReporting(t *testing.T) {
	t.Parallel()
	for name, requeue := range map[string]func(context.Context, *outbox.Relay) error{
		"Requeue": func(ctx context.Context, r *outbox.Relay) error { return r.Requeue(ctx, "a") },
		"RequeueDead": func(ctx context.Context, r *outbox.Relay) error {
			_, err := r.RequeueDead(ctx)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			broken := true
			e.pub.fail = func(outbox.Message) error {
				if broken {
					return errors.New("refused")
				}
				return nil
			}
			r := e.relay(t)
			e.enqueue(t, msg("a"), msg("b"))
			once(t, r, 0, 1)
			if err := e.giveUp(t, r, "a", "wrong tenant"); err != nil {
				t.Fatal(err)
			}
			m := dead(t, r)["a"]
			if !m.GivenUp || m.Attempts != 1 || !m.DeadAt.Equal(epoch) ||
				m.LastError != "given up: wrong tenant; last publish error: refused" {
				t.Fatalf("dead message = %+v", m)
			}
			st, err := r.Status(t.Context())
			if err != nil || st.Dead != 1 || st.GivenUp != 1 || len(st.RecentFailures) != 0 {
				t.Fatalf("Status = %+v, %v", st, err)
			}

			// Given up again before a new attempt: the publish error stays, the
			// old reason goes.
			if err := requeue(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			st, err = r.Status(t.Context())
			if err != nil || st.Dead != 0 || st.GivenUp != 0 || st.Pending != 2 {
				t.Fatalf("Status after requeue = %+v, %v", st, err)
			}
			if err := e.giveUp(t, r, "a", ""); err != nil {
				t.Fatal(err)
			}
			if m := dead(t, r)["a"]; m.LastError != "given up; last publish error: refused" {
				t.Fatalf("LastError = %q", m.LastError)
			}

			if err := requeue(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			broken = false
			once(t, r, 2, 0)
			if got := e.pub.ids(); !slices.Equal(got, []string{"a", "b"}) {
				t.Fatalf("published %v, want the requeued message first", got)
			}
		})
	}
}

func TestGiveUpReasonText(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.relay(t)
	e.enqueue(t, msg("a"), msg("b"), msg("c"))
	for _, tc := range []struct{ id, reason, want string }{
		{"a", "", "given up"},
		{"b", strings.Repeat("é", 400), "given up: " + strings.Repeat("é", 250)},
	} {
		if err := e.giveUp(t, r, tc.id, tc.reason); err != nil {
			t.Fatal(err)
		}
		if m := dead(t, r)[tc.id]; m.LastError != tc.want || !m.GivenUp {
			t.Fatalf("%s: %+v", tc.id, m)
		}
	}
	// Without a new attempt, an earlier give-up leaves nothing behind.
	if err := r.Requeue(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	if err := e.giveUp(t, r, "a", "again"); err != nil {
		t.Fatal(err)
	}
	if m := dead(t, r)["a"]; m.LastError != "given up: again" {
		t.Fatalf("LastError = %q", m.LastError)
	}
}

// A table made by the schema of v0.3 needs no change.
func TestGiveUpReleasedSchema(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := pool(t)
	for _, q := range []string{
		"DROP TABLE event_outbox",
		`CREATE TABLE event_outbox (
    id              TEXT    PRIMARY KEY,
    subject         TEXT    NOT NULL,
    type            TEXT    NOT NULL DEFAULT '',
    headers         TEXT    NOT NULL DEFAULT '{}',
    payload         BLOB    NOT NULL,
    created_at      INTEGER NOT NULL,
    next_attempt_at INTEGER NOT NULL,
    attempts        INTEGER NOT NULL DEFAULT 0,
    last_error      TEXT    NOT NULL DEFAULT '',
    published_at    INTEGER,
    dead_at         INTEGER
) STRICT`,
		"CREATE INDEX event_outbox_pending ON event_outbox (created_at) WHERE published_at IS NULL AND dead_at IS NULL",
		"CREATE INDEX event_outbox_failing ON event_outbox (created_at) WHERE published_at IS NULL AND last_error <> ''",
		"CREATE INDEX event_outbox_dead ON event_outbox (dead_at) WHERE dead_at IS NOT NULL",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := outbox.Verify(ctx, db); err != nil {
		t.Fatal(err)
	}
	r, err := outbox.NewRelay(db, &fakePub{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := outbox.Enqueue(ctx, db, msg("a")); err != nil {
		t.Fatal(err)
	}
	if err := r.GiveUp(ctx, db, "a", ""); err != nil {
		t.Fatal(err)
	}
	if !dead(t, r)["a"].GivenUp {
		t.Fatal("not marked as given up")
	}
}
