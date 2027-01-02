package auditbuffer

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// queue starts one write per ID while the writer connection is held, so that
// they are queued in this order and share a commit. It returns a function
// that releases the writer and returns the outcomes.
func queue(t *testing.T, b *Buffer, db *sqlitedb.DB, ids ...string) (finish func() []error) {
	t.Helper()
	release := holdWriter(t, db)
	results := make([]chan error, len(ids))
	for i, id := range ids {
		results[i] = make(chan error, 1)
		go func() { results[i] <- b.Write(t.Context(), audit.Event{ID: id, Action: "a.b"}) }()
		waitQueued(t, b, i+1)
	}
	return func() []error {
		release()
		errs := make([]error, len(ids))
		for i := range results {
			errs[i] = <-results[i]
		}
		return errs
	}
}

func pending(t *testing.T, b *Buffer) int64 {
	t.Helper()
	st, err := b.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return st.Pending
}

// dyingClock calls die at the next reading after it was armed.
type dyingClock struct {
	clock.Clock
	armed atomic.Bool
	die   func()
}

func (c *dyingClock) Now() time.Time {
	if c.armed.CompareAndSwap(true, false) {
		c.die()
	}
	return c.Clock.Now()
}

// A panic or runtime.Goexit during a commit must not leave the other writers
// waiting.
func TestCommitThatDoesNotReturn(t *testing.T) {
	t.Parallel()
	for name, die := range map[string]func(){"panic": func() { panic("observer") }, "goexit": runtime.Goexit} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var armed atomic.Bool
			b, db := internalBuffer(t, sqlitedb.WithObserver(func(info sqlitedb.TxInfo) {
				if info.Name == "auditbuffer.write" && armed.CompareAndSwap(true, false) {
					die()
				}
			}))
			release := holdWriter(t, db)
			gone := make(chan struct{})
			go func() {
				defer close(gone)
				defer func() { _ = recover() }()
				_ = b.Write(t.Context(), audit.Event{ID: "leader", Action: "a.b"})
				t.Error("the leading write returned")
			}()
			waitQueued(t, b, 1)
			second := make(chan error, 1)
			go func() { second <- b.Write(t.Context(), audit.Event{ID: "second", Action: "a.b"}) }()
			waitQueued(t, b, 2)
			armed.Store(true)
			release()
			<-gone
			err := <-second
			if !errors.Is(err, ErrNotStored) || !strings.Contains(err.Error(), "outcome unknown") {
				t.Errorf("second = %v, want ErrNotStored with an unknown outcome", err)
			}
			if err := b.Write(t.Context(), audit.Event{ID: "third", Action: "a.b"}); err != nil {
				t.Errorf("third = %v", err)
			}
		})
	}
}

// The clock is the caller's code: it may die, but not with the lead or a lock.
func TestClockThatDoesNotReturn(t *testing.T) {
	t.Parallel()
	for name, die := range map[string]func(){"panic": func() { panic("clock") }, "goexit": runtime.Goexit} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, _ := internalBuffer(t)
			clk := &dyingClock{Clock: clock.System(), die: die}
			b.clk = clk
			// The reading of a commit, that of a refused write and that of an
			// event without a time.
			at := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
			for i, e := range []audit.Event{
				{ID: "a", Action: "a.b", Time: at},
				{ID: "\xff", Action: "a.b", Time: at},
				{ID: "b", Action: "a.b"},
			} {
				clk.armed.Store(true)
				gone := make(chan struct{})
				go func() {
					defer close(gone)
					defer func() { _ = recover() }()
					_ = b.Write(t.Context(), e)
					t.Errorf("write %d returned", i)
				}()
				<-gone
				if err := b.Write(t.Context(), audit.Event{ID: "after", Action: "a.b"}); err != nil {
					t.Errorf("write after %d = %v", i, err)
				}
			}
		})
	}
}

// A Delivered write of a repeat without a Time is answered by the delivery of
// the stored event, which has another time.
func TestDeliveredRepeatWithoutATime(t *testing.T) {
	t.Parallel()
	b, db := internalBuffer(t)
	if err := b.Write(t.Context(), audit.Event{ID: "a", Action: "a.b"}); err != nil {
		t.Fatal(err)
	}
	b.level = func(audit.Event) Level { return Delivered }
	release := holdWriter(t, db)
	result := make(chan error, 1)
	go func() { result <- b.Write(t.Context(), audit.Event{ID: "a", Action: "a.b"}) }()
	waitQueued(t, b, 1)
	var payload []byte
	if err := db.Read().QueryRowContext(t.Context(), "SELECT payload FROM audit_outbox").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	// Delivered while the repeat waits for its commit.
	if err := (publisher{b}).Publish(t.Context(), outbox.Message{ID: "a", Payload: payload}); err != nil {
		t.Fatal(err)
	}
	b.tell(true) // as the round does once the relay recorded it
	release()
	if err := <-result; err != nil {
		t.Errorf("Write = %v", err)
	}
}

// After a busy commit the writes are not tried one by one: each try would
// wait for the writer again.
func TestNoRetryOneByOneWhenBusy(t *testing.T) {
	t.Parallel()
	var (
		c    commits
		busy atomic.Bool
	)
	db := sqlitetest.Open(t, sqlitetest.TxMax(0),
		sqlitetest.With(sqlitedb.WithSynchronous(sqlitedb.SynchronousFull),
			sqlitedb.WithMaxAttempts(1), sqlitedb.WithObserver(c.observe)),
		sqlitetest.CommitFault(func(name string) error {
			if name == "auditbuffer.write" && busy.CompareAndSwap(true, false) {
				return sqlitetest.Busy()
			}
			return nil
		}))
	b, err := New(t.Context(), db, To(&audit.MemorySink{}))
	if err != nil {
		t.Fatal(err)
	}
	finish := queue(t, b, db, "a", "b", "c")
	busy.Store(true)
	for i, err := range finish() {
		if !errors.Is(err, ErrNotStored) || !sqlitedb.IsBusy(err) {
			t.Errorf("write %d = %v, want ErrNotStored for a busy database", i, err)
		}
	}
	if n := c.count(); n != 1 {
		t.Errorf("%d commits, want 1", n)
	}
}

// An older event under the same ID must not answer a Delivered write.
func TestDeliveredMatchesTheContent(t *testing.T) {
	t.Parallel()
	b, db := internalBuffer(t)
	b.to = publisherFunc(func(_ context.Context, m outbox.Message) error {
		if strings.Contains(string(m.Payload), "older") {
			return nil
		}
		return errRefusedByTest
	})
	b.level = func(audit.Event) Level { return Delivered }
	release := holdWriter(t, db)
	result := make(chan error, 1)
	e := audit.Event{ID: "a", Action: "a.b", Reason: "newer"}
	go func() { result <- b.Write(t.Context(), e) }()
	waitQueued(t, b, 1)
	// The older event was on its way while the newer one was being written.
	if err := (publisher{b}).Publish(t.Context(), outbox.Message{ID: "a", Payload: []byte(`{"Reason":"older"}`)}); err != nil {
		t.Fatal(err)
	}
	b.tell(true)
	release()
	waitStored(t, b, "a")
	var payload []byte
	if err := db.Read().QueryRowContext(t.Context(), "SELECT payload FROM audit_outbox").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	_ = (publisher{b}).Publish(t.Context(), outbox.Message{ID: "a", Payload: payload})
	b.tell(true)
	if err := <-result; !errors.Is(err, ErrRefused) {
		t.Errorf("Write = %v, want the answer to its own content, ErrRefused", err)
	}
}

func TestFailedCommitFailsEveryWriter(t *testing.T) {
	t.Parallel()
	errDisk := errors.New("disk on fire")
	var broken atomic.Bool
	b, db := internalBuffer(t, sqlitedb.WithCommitFault(func(name string) error {
		if name == "auditbuffer.write" && broken.Load() {
			return errDisk
		}
		return nil
	}))
	finish := queue(t, b, db, "a", "b", "c")
	broken.Store(true)
	for i, err := range finish() {
		if !errors.Is(err, ErrNotStored) || !errors.Is(err, errDisk) {
			t.Errorf("writer %d = %v, want ErrNotStored with the cause", i, err)
		}
	}
	broken.Store(false)
	st, err := b.Status(t.Context())
	if err != nil || st.Lost != 3 || st.Pending != 0 {
		t.Errorf("Status = %+v, %v", st, err)
	}
}

// One writer's event must not fail the others of its commit.
func TestOneBadEventDoesNotFailTheBatch(t *testing.T) {
	t.Parallel()
	b, db := internalBuffer(t)
	if _, err := db.Write().ExecContext(t.Context(), `CREATE TRIGGER reject BEFORE INSERT ON audit_outbox
WHEN NEW.id = 'bad' BEGIN SELECT RAISE(ROLLBACK, 'rejected'); END`); err != nil {
		t.Fatal(err)
	}
	errs := queue(t, b, db, "a", "bad", "c")()
	if errs[0] != nil || !errors.Is(errs[1], ErrNotStored) || errs[2] != nil {
		t.Errorf("writes = %v", errs)
	}
	if n := pending(t, b); n != 2 {
		t.Errorf("%d pending, want 2", n)
	}
}

func TestLeaderContextDoesNotCancelTheCommit(t *testing.T) {
	t.Parallel()
	b, db := internalBuffer(t)
	release := holdWriter(t, db)
	ctx, cancel := context.WithCancel(t.Context())
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- b.Write(ctx, audit.Event{ID: "first", Action: "a.b"}) }()
	waitQueued(t, b, 1)
	go func() { second <- b.Write(t.Context(), audit.Event{ID: "second", Action: "a.b"}) }()
	waitQueued(t, b, 2)
	cancel()
	release()
	if err1, err2 := <-first, <-second; err1 != nil || err2 != nil {
		t.Errorf("writes = %v, %v", err1, err2)
	}
	if n := pending(t, b); n != 2 {
		t.Errorf("%d pending, want 2", n)
	}
}

// A writer that has the lead commits although its context ended: which of the
// two it notices first is random, so try often.
func TestCancelledLeaderStillCommits(t *testing.T) {
	t.Parallel()
	b, _ := internalBuffer(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for i := range 40 {
		req := newRequest()
		req.id, req.action, req.payload = strings.Repeat("a", i+1), "a.b", []byte("{}")
		if err := b.submit(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	if n := pending(t, b); n != 40 {
		t.Errorf("%d pending, want 40", n)
	}
}

func TestOneCommitSharesTheLimits(t *testing.T) {
	t.Parallel()
	b, db := internalBuffer(t)
	b.maxEvents, b.reserve = 3, 0
	full := 0
	for _, err := range queue(t, b, db, "a", "b", "c", "d", "e")() {
		if errors.Is(err, ErrFull) {
			full++
		} else if err != nil {
			t.Error(err)
		}
	}
	if full != 2 || pending(t, b) != 3 {
		t.Errorf("%d refused and %d pending, want 2 and 3", full, pending(t, b))
	}
}

var errRefusedByTest = backoff.Permanent(errors.New("refused by the test"))

// publisherFunc is an outbox.Publisher made of a function.
type publisherFunc func(context.Context, outbox.Message) error

func (f publisherFunc) Publish(ctx context.Context, m outbox.Message) error { return f(ctx, m) }

// waitStored waits until the event is pending.
func waitStored(t *testing.T, b *Buffer, id string) {
	t.Helper()
	deadline := time.After(time.Minute)
	for {
		st, err := b.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if st.HeadID == id {
			return
		}
		select {
		case <-deadline:
			t.Fatal("the event was never stored")
		default:
			runtime.Gosched()
		}
	}
}

// The order, not the due time, decides which event is waited for.
func TestUntilNextIsTheHeadsTime(t *testing.T) {
	t.Parallel()
	db, err := sqlitedb.Open(t.Context(), filepath.Join(t.TempDir(), "a.db"),
		sqlitedb.WithSynchronous(sqlitedb.SynchronousFull))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	b, err := New(t.Context(), db, To(&audit.MemorySink{}), WithClock(clock.NewFake(now)))
	if err != nil {
		t.Fatal(err)
	}
	// Inserted later but created earlier, so it is the head.
	for _, row := range []struct {
		id            string
		created, next time.Time
	}{
		{"second", now.Add(-time.Second), now},
		{"head", now.Add(-time.Minute), now.Add(20 * time.Second)},
	} {
		_, err := db.Write().ExecContext(t.Context(), `INSERT INTO audit_outbox (id, subject, payload, created_at, next_attempt_at)
VALUES (?, ?, x'', ?, ?)`, row.id, DefaultSubject, sqlitedb.Millis(row.created), sqlitedb.Millis(row.next))
		if err != nil {
			t.Fatal(err)
		}
	}
	wait, err := b.untilNext(t.Context())
	if err != nil || wait != 20*time.Second {
		t.Errorf("untilNext = %v, %v, want 20s", wait, err)
	}
}
