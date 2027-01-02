package auditbuffer_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditbuffer"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// writing starts a Write of the event with this ID and returns its answer.
func writing(tb testing.TB, b *auditbuffer.Buffer, id string) chan error {
	tb.Helper()
	result := make(chan error, 1)
	go func() { result <- b.Write(context.Background(), event(id)) }()
	return result
}

// answered returns what a Write returned, if it did, and leaves it to be
// received again.
func answered(result chan error) (bool, error) {
	synctest.Wait()
	select {
	case err := <-result:
		result <- err
		return true, err
	default:
		return false, nil
	}
}

// holdingSink answers with answer and takes the only write connection with it,
// so that the outcome cannot be recorded until the connection is closed.
func holdingSink(tb testing.TB, db *sqlitedb.DB, answer func() error) (audit.Sink, <-chan *sql.Conn) {
	tb.Helper()
	held := make(chan *sql.Conn, 1)
	return audit.SinkFunc(func(context.Context, audit.Event) error {
		conn, err := db.Write().Conn(context.Background()) //nolint:contextcheck // held by the test
		if err != nil {
			tb.Errorf("Conn: %v", err)
			return err
		}
		held <- conn
		return answer()
	}), held
}

// A waiting write is told only once the database shows what it is told.
func TestWriteIsToldAfterTheOutcomeIsRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  error
		refused bool
		stop    bool // Run is stopped while the outcome waits to be recorded
	}{
		{name: "delivered"},
		{name: "delivered, stopping", stop: true},
		{name: "refused", answer: audit.ErrInvalidEvent, refused: true},
		{name: "refused, stopping", answer: audit.ErrInvalidEvent, refused: true, stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				db := tempDB(t)
				sink, held := holdingSink(t, db, func() error { return tc.answer })
				b := newBuffer(t, db, auditbuffer.To(sink), auditbuffer.WithLevel(delivered))
				ctx, cancel := context.WithCancel(context.Background())
				stopped := make(chan error, 1)
				go func() { stopped <- b.Run(ctx) }()

				result := writing(t, b, "a")
				conn := <-held
				if ok, err := answered(result); ok {
					t.Errorf("Write = %v before the outcome was recorded", err)
				}
				if tc.stop {
					cancel()
					synctest.Wait()
				}
				if err := conn.Close(); err != nil {
					t.Fatal(err)
				}
				err := <-result
				if tc.refused {
					if !errors.Is(err, auditbuffer.ErrRefused) {
						t.Errorf("Write = %v, want ErrRefused", err)
					}
					// What the caller does at once finds the dead event.
					if n, err := b.Requeue(context.Background()); n != 1 || err != nil {
						t.Errorf("Requeue = %d, %v, want 1", n, err)
					}
				} else if st := status(t, b); err != nil || st.Pending != 0 {
					t.Errorf("Write = %v with status %+v", err, st)
				}

				cancel()
				if err := <-stopped; !errors.Is(err, context.Canceled) {
					t.Errorf("Run = %v", err)
				}
				// A requeued event may have been sent again.
				select {
				case conn := <-held:
					if err := conn.Close(); err != nil {
						t.Error(err)
					}
				default:
				}
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// A write is answered while the next event is still being sent.
func TestWriteIsNotHeldByTheNextDelivery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := tempDB(t)
		next := make(chan struct{})
		sink := audit.SinkFunc(func(_ context.Context, e audit.Event) error {
			if e.ID == "b" {
				<-next
			}
			return nil
		})
		b := newBuffer(t, db, auditbuffer.To(sink), auditbuffer.WithLevel(delivered))
		first := writing(t, b, "a")
		synctest.Wait()
		second := writing(t, b, "b")
		synctest.Wait()
		stop := run(t, b) // one round takes both
		if ok, err := answered(first); !ok || err != nil {
			t.Errorf("first Write answered = %t, %v, want nil", ok, err)
		}
		close(next)
		if err := <-second; err != nil {
			t.Errorf("second Write = %v", err)
		}
		stop()
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
}

// A refusal that cannot be recorded is not reported: the event is still
// pending and is sent again. An acceptance is reported, as the destination has
// the event.
func TestWriteWhenTheOutcomeCannotBeRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, column string
		answer       error
		recovers     bool
		want         []error
		not          error
		attempts     int
	}{
		{name: "accepted", column: "published_at", attempts: 1},
		{
			name: "refused", column: "dead_at", answer: audit.ErrInvalidEvent,
			want: []error{auditbuffer.ErrNotDelivered}, not: auditbuffer.ErrRefused,
		},
		{
			name: "refused, then recorded", column: "dead_at", answer: audit.ErrInvalidEvent, recovers: true,
			want: []error{auditbuffer.ErrNotDelivered, auditbuffer.ErrRefused}, attempts: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				db := tempDB(t)
				dst := &destination{err: tc.answer}
				b := newBuffer(t, db, auditbuffer.To(dst), auditbuffer.WithLevel(delivered))
				execSQL(t, db, "CREATE TRIGGER unrecorded BEFORE UPDATE OF "+tc.column+
					" ON audit_outbox BEGIN SELECT RAISE(ABORT, 'cannot record'); END")
				stop := run(t, b)
				result := writing(t, b, "a")
				synctest.Wait()
				if tc.recovers {
					if ok, err := answered(result); ok {
						t.Errorf("Write = %v while the refusal is not recorded", err)
					}
					execSQL(t, db, "DROP TRIGGER unrecorded")
				}
				err := <-result
				if len(tc.want) == 0 && err != nil {
					t.Errorf("Write = %v, want nil", err)
				}
				for _, want := range tc.want {
					if !errors.Is(err, want) {
						t.Errorf("Write = %v, want %v", err, want)
					}
				}
				if tc.not != nil && errors.Is(err, tc.not) {
					t.Errorf("Write = %v, must not be %v", err, tc.not)
				}
				if n := dst.attempts(); tc.attempts != 0 && n != tc.attempts {
					t.Errorf("%d attempts, want %d", n, tc.attempts)
				}
				stop()
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// A refusal that arrives as Run stops is not recorded, so it is not reported.
func TestWriteWhenRefusedWhileStopping(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := tempDB(t)
		ctx, cancel := context.WithCancel(context.Background())
		sink := audit.SinkFunc(func(context.Context, audit.Event) error {
			cancel()
			return audit.ErrInvalidEvent
		})
		b := newBuffer(t, db, auditbuffer.To(sink), auditbuffer.WithLevel(delivered))
		stopped := make(chan error, 1)
		go func() { stopped <- b.Run(ctx) }()
		err := <-writing(t, b, "a")
		if !errors.Is(err, auditbuffer.ErrNotDelivered) || errors.Is(err, auditbuffer.ErrRefused) {
			t.Errorf("Write = %v, want ErrNotDelivered alone", err)
		}
		if err := <-stopped; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
		if st := status(t, b); st.Pending != 1 || st.Dead != 0 {
			t.Errorf("status: %+v", st)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
}

// A write that waits for an event given up by hand is not told so: its wait
// ends as for any undelivered event. Writing the event again is refused.
func TestWriteWaitingForAGivenUpEvent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := tempDB(t)
		b := newBuffer(t, db, auditbuffer.To(&destination{err: errDown}), auditbuffer.WithLevel(delivered))
		result := writing(t, b, "a")
		synctest.Wait()
		if err := b.GiveUp(context.Background(), "a", "never accepted"); err != nil {
			t.Fatal(err)
		}
		err := <-result
		if !errors.Is(err, auditbuffer.ErrNotDelivered) || errors.Is(err, auditbuffer.ErrRefused) {
			t.Errorf("Write = %v, want ErrNotDelivered alone", err)
		}
		if err := <-writing(t, b, "a"); !errors.Is(err, auditbuffer.ErrRefused) {
			t.Errorf("Write again = %v, want ErrRefused", err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
}
