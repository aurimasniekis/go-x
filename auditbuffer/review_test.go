package auditbuffer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditbuffer"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

func execSQL(tb testing.TB, db *sqlitedb.DB, query string) {
	tb.Helper()
	if _, err := db.Write().ExecContext(context.Background(), query); err != nil {
		tb.Fatalf("%s: %v", query, err)
	}
}

func count(tb testing.TB, db *sqlitedb.DB, table string) (n int) {
	tb.Helper()
	if err := db.Read().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
		tb.Fatal(err)
	}
	return n
}

// An ID that is not UTF-8 is refused: encoding would make different ones one.
func TestInvalidUTF8ID(t *testing.T) {
	t.Parallel()
	b := newBuffer(t, tempDB(t), auditbuffer.To(&destination{}))
	for _, id := range []string{"a\xff", "a\xfe"} {
		err := b.Write(t.Context(), event(id))
		if !errors.Is(err, auditbuffer.ErrNotStored) || !errors.Is(err, audit.ErrInvalidEvent) {
			t.Errorf("Write(%q) = %v, want ErrNotStored and ErrInvalidEvent", id, err)
		}
	}
	if st := status(t, b); st.Lost != 2 || st.Pending != 0 {
		t.Errorf("status: %+v", st)
	}
}

// The limit of what Delivered can tell with a destination that compares IDs
// only, as documented at Write.
func TestReusedIDAtADestinationThatComparesIDs(t *testing.T) {
	t.Parallel()
	dst := &destination{} // drops an ID it has
	b := newBuffer(t, tempDB(t), auditbuffer.To(dst),
		auditbuffer.WithLevel(delivered), auditbuffer.WithDeliveryWait(time.Minute))
	run(t, b)
	write(t, b, "a")
	until(t, nil, func() bool { return status(t, b).Delivered == 1 })
	other := event("a")
	other.Reason = "something else"
	if err := b.Write(t.Context(), other); err != nil {
		t.Fatalf("Write = %v", err)
	}
	if got := dst.stored(); len(got) != 1 || got[0].Reason != "" {
		t.Errorf("the destination holds %+v", got)
	}
}

// The chain tells a reused ID from a repeated event.
func TestReusedIDIsRefusedByTheChain(t *testing.T) {
	t.Parallel()
	chain, err := auditchain.New(t.Context(), tempDB(t))
	if err != nil {
		t.Fatal(err)
	}
	b := newBuffer(t, tempDB(t), auditbuffer.To(chain),
		auditbuffer.WithLevel(delivered), auditbuffer.WithDeliveryWait(time.Minute))
	run(t, b)
	write(t, b, "a")
	until(t, nil, func() bool { return status(t, b).Delivered == 1 })
	other := event("a")
	other.Reason = "something else"
	if err := b.Write(t.Context(), other); !errors.Is(err, auditbuffer.ErrRefused) {
		t.Fatalf("Write = %v, want ErrRefused", err)
	}
	until(t, nil, func() bool { return status(t, b).Dead == 1 })
}

// An event the destination never takes is given up, stays visible and can be
// discarded.
func TestGiveUpAndDiscard(t *testing.T) {
	t.Parallel()
	dst := &destination{}
	to := auditbuffer.To(audit.SinkFunc(func(ctx context.Context, e audit.Event) error {
		if e.ID == "poison" {
			panic("cannot take this one")
		}
		return dst.Write(ctx, e)
	}))
	var log syncBuffer
	clk := clock.NewFake(start)
	b := newBuffer(t, tempDB(t), to, auditbuffer.WithClock(clk),
		auditbuffer.WithMaxEvents(2), auditbuffer.WithReserve(0),
		auditbuffer.WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	write(t, b, "poison", "good")
	run(t, b)
	until(t, nil, func() bool { return status(t, b).HeadAttempts > 0 })
	st := status(t, b)
	if st.HeadID != "poison" || st.LastError != "destination panicked: cannot take this one" {
		t.Errorf("status: %+v", st)
	}

	ctx := t.Context()
	for _, tc := range []struct {
		id, reason string
		want       error
	}{
		{"poison", "", auditbuffer.ErrInvalidOption},
		{"good", "why", outbox.ErrNotFirst},
		{"unknown", "why", outbox.ErrNotPending},
	} {
		if err := b.GiveUp(ctx, tc.id, tc.reason); !errors.Is(err, tc.want) {
			t.Errorf("GiveUp(%s, %q) = %v, want %v", tc.id, tc.reason, err, tc.want)
		}
	}
	var err error
	until(t, nil, func() bool {
		err = b.GiveUp(ctx, "poison", "never accepted")
		return !errors.Is(err, outbox.ErrBeingSent)
	})
	if err != nil {
		t.Fatalf("GiveUp = %v", err)
	}
	until(t, clk, func() bool { return status(t, b).Delivered == 1 })
	if st := status(t, b); st.Dead != 1 || st.Pending != 0 || st.HeadID != "" {
		t.Errorf("status: %+v", st)
	}
	page, err := b.ListDead(ctx, outbox.ListDeadOptions{})
	if err != nil || len(page.Messages) != 1 {
		t.Fatalf("ListDead = %+v, %v", page, err)
	}
	if m := page.Messages[0]; m.ID != "poison" || !m.GivenUp || !strings.Contains(m.LastError, "never accepted") {
		t.Errorf("dead event: %+v", m)
	}
	if err := b.Write(ctx, event("poison")); !errors.Is(err, auditbuffer.ErrRefused) && err != nil {
		t.Errorf("Write again = %v", err)
	}

	// The dead event takes room until it is discarded.
	write(t, b, "more")
	until(t, nil, func() bool { return status(t, b).Delivered == 2 })
	if st := status(t, b); st.PendingBytes != 0 || st.Dead != 1 {
		t.Errorf("status: %+v", st)
	}
	for _, tc := range []struct {
		id, reason string
		want       error
	}{
		{"poison", "", auditbuffer.ErrInvalidOption},
		{"good", "why", auditbuffer.ErrNotDead},
		{"poison", "looked at it", nil},
		{"poison", "again", auditbuffer.ErrNotDead},
	} {
		if err := b.Discard(ctx, tc.id, tc.reason); !errors.Is(err, tc.want) {
			t.Errorf("Discard(%s, %q) = %v, want %v", tc.id, tc.reason, err, tc.want)
		}
	}
	if st := status(t, b); st.Dead != 0 || st.Discarded != 1 {
		t.Errorf("status: %+v", st)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	for _, err := range []error{b.GiveUp(ended, "more", "why"), b.Discard(ended, "more", "why")} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("with an ended context: %v", err)
		}
	}
	for _, want := range []string{"event given up", "never accepted", "dead event discarded", "looked at it"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log has no %q", want)
		}
	}
}

// An event counts its ID twice, its action, the subject and its JSON.
func TestEventSize(t *testing.T) {
	t.Parallel()
	e := event(strings.Repeat("i", 100))
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	size := int64(2*len(e.ID) + len(auditbuffer.DefaultSubject) + len(e.Action) + len(data))

	db := tempDB(t)
	b := newBuffer(t, db, auditbuffer.To(&destination{}), auditbuffer.WithMaxEventBytes(size))
	if err := b.Write(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if st := status(t, b); st.PendingBytes != size {
		t.Errorf("PendingBytes = %d, want %d", st.PendingBytes, size)
	}
	big := e
	big.ID += "i"
	err = b.Write(t.Context(), big)
	if !errors.Is(err, auditbuffer.ErrNotStored) || !errors.Is(err, auditbuffer.ErrTooLarge) {
		t.Fatalf("Write = %v, want ErrTooLarge", err)
	}
	if st := status(t, b); st.Lost != 1 {
		t.Errorf("status: %+v", st)
	}
	// A restart counts the same.
	execSQL(t, db, "UPDATE audit_outbox_usage SET events = 99, bytes = 99999")
	b = newBuffer(t, db, auditbuffer.To(&destination{}))
	if st := status(t, b); st.Pending != 1 || st.PendingBytes != size {
		t.Errorf("status after the recount: %+v", st)
	}
}

func TestBytesUsedCount(t *testing.T) {
	t.Parallel()
	db := tempDB(t)
	write(t, newBuffer(t, db, auditbuffer.To(&destination{})), "a")
	one := status(t, newBuffer(t, db, auditbuffer.To(&destination{}))).PendingBytes
	b := newBuffer(t, db, auditbuffer.To(&destination{}),
		auditbuffer.WithMaxBytes(2*one-1), auditbuffer.WithReserve(0))
	if err := b.Write(t.Context(), event("b")); !errors.Is(err, auditbuffer.ErrFull) {
		t.Errorf("Write = %v, want ErrFull", err)
	}
}

// The setting is checked at every commit, not only by New.
func TestSyncWeakenedLater(t *testing.T) {
	t.Parallel()
	db := tempDB(t)
	b := newBuffer(t, db, auditbuffer.To(&destination{}))
	execSQL(t, db, "PRAGMA synchronous = NORMAL")
	err := b.Write(t.Context(), event("a"))
	if !errors.Is(err, auditbuffer.ErrNotStored) || !errors.Is(err, auditbuffer.ErrNotDurable) {
		t.Fatalf("Write = %v, want ErrNotStored and ErrNotDurable", err)
	}
	execSQL(t, db, "PRAGMA synchronous = FULL")
	write(t, b, "a")
}

// A failed commit keeps the count of lost events, and a stored gap event
// takes it down.
func TestGapCount(t *testing.T) {
	t.Parallel()
	var (
		mu     sync.Mutex
		broken bool
	)
	setBroken := func(v bool) { mu.Lock(); defer mu.Unlock(); broken = v }
	db := openDB(t, filepath.Join(t.TempDir(), "a.db"), sqlitedb.WithCommitFault(func(name string) error {
		mu.Lock()
		defer mu.Unlock()
		if broken && name == "auditbuffer.write" {
			return errDown
		}
		return nil
	}))
	dst := &destination{}
	b := newBuffer(t, db, auditbuffer.To(dst), auditbuffer.WithMaxEventBytes(1000))
	big := event("big")
	big.Reason = strings.Repeat("x", 1000)
	lose := func() {
		if err := b.Write(t.Context(), big); !errors.Is(err, auditbuffer.ErrTooLarge) {
			t.Fatalf("Write = %v", err)
		}
	}
	lose()
	setBroken(true)
	if err := b.Write(t.Context(), event("a")); !errors.Is(err, auditbuffer.ErrNotStored) {
		t.Fatalf("Write = %v", err)
	}
	setBroken(false)
	write(t, b, "b", "c")
	lose()
	write(t, b, "d")
	run(t, b)
	until(t, nil, func() bool { return len(dst.stored()) == 5 })
	var got []string
	events := dst.stored()
	for i := range events {
		if events[i].Action == auditbuffer.ActionGap {
			got = append(got, fmt.Sprint("gap ", events[i].Details["count"]))
		} else {
			got = append(got, events[i].ID)
		}
	}
	if want := []string{"gap 2", "b", "c", "gap 1", "d"}; !slices.Equal(got, want) {
		t.Errorf("delivered %q, want %q", got, want)
	}
}

// offsetClock is a clock that can be set back.
type offsetClock struct {
	clock.Clock
	mu     sync.Mutex
	offset time.Duration
}

func (c *offsetClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Clock.Now().Add(c.offset)
}

func (c *offsetClock) set(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset = d
}

func TestClockGoesBack(t *testing.T) {
	t.Parallel()
	dst := &destination{err: errDown}
	fake := clock.NewFake(start)
	clk := &offsetClock{Clock: fake}
	b := newBuffer(t, tempDB(t), auditbuffer.To(dst), auditbuffer.WithClock(clk))
	write(t, b, "a")
	run(t, b)
	// The write left a wake, so Run goes round twice before it sleeps: two
	// timers, the first of them abandoned. Only then has it read the clock for
	// the last time.
	if err := fake.AwaitWaiters(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	if st := status(t, b); st.HeadAttempts != 1 {
		t.Fatalf("status: %+v", st)
	}
	dst.fail(nil)
	clk.set(-time.Hour)
	if st := status(t, b); st.Oldest != time.Hour {
		t.Errorf("Oldest = %v, want the hour the clock went back", st.Oldest)
	}
	if _, err := b.Requeue(t.Context()); err != nil { // wakes Run
		t.Fatal(err)
	}
	// The fake clock is never advanced.
	until(t, nil, func() bool { return len(dst.stored()) == 1 })
}

// An outcome that cannot be recorded is retried after the delay, however many
// writes arrive, and counted once.
func TestUnrecordedOutcomeBacksOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dst := &destination{}
		db := tempDB(t)
		b := newBuffer(t, db, auditbuffer.To(dst),
			auditbuffer.WithPolicy(backoff.Policy{Base: time.Hour, Max: time.Hour}))
		execSQL(t, db, `CREATE TRIGGER unrecorded BEFORE UPDATE OF published_at ON audit_outbox
BEGIN SELECT RAISE(ABORT, 'cannot record'); END`)
		write(t, b, "a")
		stop := run(t, b)
		synctest.Wait()
		write(t, b, "b", "c")
		synctest.Wait()
		if n := dst.attempts(); n != 1 {
			t.Errorf("%d attempts before the delay passed, want 1", n)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if n, st := dst.attempts(), status(t, b); n != 2 || st.Delivered != 0 {
			t.Errorf("%d attempts, status %+v", n, st)
		}
		execSQL(t, db, "DROP TRIGGER unrecorded")
		time.Sleep(time.Hour)
		synctest.Wait()
		if st := status(t, b); st.Delivered != 3 || st.Pending != 0 {
			t.Errorf("status: %+v", st)
		}
		stop()
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
}

// An application's own outbox is not taken over.
func TestNewLeavesOtherOutboxesAlone(t *testing.T) {
	t.Parallel()
	db := tempDB(t)
	if err := outbox.Install(t.Context(), db.Write()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"sent", "waiting"} {
		if _, err := outbox.Enqueue(t.Context(), db.Write(), outbox.Message{ID: id, Subject: "orders"}); err != nil {
			t.Fatal(err)
		}
	}
	execSQL(t, db, "UPDATE event_outbox SET published_at = 1 WHERE id = 'sent'")

	newBuffer(t, db, auditbuffer.To(&destination{})) // its own table by default
	_, err := auditbuffer.New(t.Context(), db, auditbuffer.To(&destination{}),
		auditbuffer.WithTable(string(outbox.DefaultTable)))
	if !errors.Is(err, auditbuffer.ErrInvalidOption) {
		t.Fatalf("New = %v, want ErrInvalidOption", err)
	}
	if n := count(t, db, "event_outbox"); n != 2 {
		t.Errorf("%d rows left, want 2", n)
	}
	if n := count(t, db, "sqlite_schema WHERE name LIKE 'event_outbox_usage%'"); n != 0 {
		t.Errorf("%d objects of the buffer were left behind", n)
	}
}

func TestStartRemovesPublishedRows(t *testing.T) {
	t.Parallel()
	db := tempDB(t)
	write(t, newBuffer(t, db, auditbuffer.To(&destination{})), "a", "b")
	execSQL(t, db, "UPDATE audit_outbox SET published_at = 1 WHERE id = 'a'")
	b := newBuffer(t, db, auditbuffer.To(&destination{}))
	if n := count(t, db, "audit_outbox"); n != 1 {
		t.Errorf("%d rows, want 1", n)
	}
	if st := status(t, b); st.Pending != 1 {
		t.Errorf("status: %+v", st)
	}
}

// Damage that nothing but PRAGMA quick_check notices.
func TestNewRunsQuickCheck(t *testing.T) {
	t.Parallel()
	db := tempDB(t)
	newBuffer(t, db, auditbuffer.To(&destination{}))
	execSQL(t, db, "PRAGMA ignore_check_constraints = ON")
	execSQL(t, db, "INSERT INTO audit_outbox_usage (id, events, bytes) VALUES (2, 0, 0)")
	execSQL(t, db, "PRAGMA ignore_check_constraints = OFF")
	if _, err := auditbuffer.New(t.Context(), db, auditbuffer.To(&destination{})); !sqlitedb.IsCorrupt(err) {
		t.Errorf("New = %v, want a corrupt database", err)
	}
}
