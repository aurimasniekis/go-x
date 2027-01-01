package auditbuffer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/audit/audittest"
	"github.com/aurimasniekis/go-x/auditbuffer"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

func delivered(audit.Event) auditbuffer.Level { return auditbuffer.Delivered }

func TestConformance(t *testing.T) {
	t.Parallel()
	audittest.Run(t, func(t *testing.T) audittest.Harness {
		t.Helper()
		dst := &audit.MemorySink{}
		// Every Write returns once the destination has the event.
		b := newBuffer(t, tempDB(t), auditbuffer.To(dst),
			auditbuffer.WithLevel(delivered), auditbuffer.WithDeliveryWait(time.Minute))
		run(t, b)
		return audittest.Harness{
			Sink:   b,
			Events: func(context.Context) ([]audit.Event, error) { return dst.Events(), nil },
		}
	})
}

func TestNewRefusesWeakerSync(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode sqlitedb.Synchronous
		want error
	}{
		{sqlitedb.SynchronousOff, auditbuffer.ErrNotDurable},
		{sqlitedb.SynchronousNormal, auditbuffer.ErrNotDurable},
		{sqlitedb.SynchronousFull, nil},
		{sqlitedb.SynchronousExtra, nil},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			t.Parallel()
			db := openDB(t, filepath.Join(t.TempDir(), "a.db"), sqlitedb.WithSynchronous(tc.mode))
			_, err := auditbuffer.New(t.Context(), db, auditbuffer.To(&destination{}))
			if !errors.Is(err, tc.want) {
				t.Fatalf("New = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestNewInvalidOptions(t *testing.T) {
	t.Parallel()
	db := tempDB(t)
	to := auditbuffer.To(&destination{})
	for name, opt := range map[string]auditbuffer.Option{
		"max events":    auditbuffer.WithMaxEvents(0),
		"max bytes":     auditbuffer.WithMaxBytes(-1),
		"reserve low":   auditbuffer.WithReserve(-1),
		"reserve high":  auditbuffer.WithReserve(101),
		"all reserved":  auditbuffer.WithReserve(100),
		"no room":       auditbuffer.WithMaxEvents(1), // with the default reserve
		"no bytes":      auditbuffer.WithMaxBytes(1),
		"event bytes":   auditbuffer.WithMaxEventBytes(0),
		"delivery wait": auditbuffer.WithDeliveryWait(0),
		"subject":       auditbuffer.WithSubject(""),
		"table":         auditbuffer.WithTable("a b"),
		"policy":        auditbuffer.WithPolicy(backoff.Policy{Jitter: 2}),
	} {
		if _, err := auditbuffer.New(t.Context(), db, to, opt); !errors.Is(err, auditbuffer.ErrInvalidOption) {
			t.Errorf("%s: New = %v, want ErrInvalidOption", name, err)
		}
	}
	if _, err := auditbuffer.New(t.Context(), nil, to); !errors.Is(err, auditbuffer.ErrInvalidOption) {
		t.Errorf("nil database: %v", err)
	}
	if _, err := auditbuffer.New(t.Context(), db, auditbuffer.To(nil)); !errors.Is(err, auditbuffer.ErrInvalidOption) {
		t.Errorf("nil destination: %v", err)
	}
}

func TestDeliversInOrderAndEmpties(t *testing.T) {
	t.Parallel()
	dst := &destination{}
	clk := clock.NewFake(start)
	b := newBuffer(t, tempDB(t), auditbuffer.To(dst), auditbuffer.WithClock(clk))
	write(t, b, "c", "a", "b")
	clk.Advance(time.Minute)
	st := status(t, b)
	if st.Pending != 3 || st.PendingBytes <= 0 || st.Oldest != time.Minute || !st.LastDelivered.IsZero() {
		t.Fatalf("status before delivery: %+v", st)
	}
	run(t, b)
	until(t, nil, func() bool { return status(t, b).Delivered == 3 && status(t, b).Pending == 0 })
	if got := dst.storedIDs(); !slices.Equal(got, []string{"c", "a", "b"}) {
		t.Errorf("delivered %v", got)
	}
	st = status(t, b)
	if st.PendingBytes != 0 || st.Oldest != 0 || !st.LastDelivered.Equal(start.Add(time.Minute)) || st.LastError != "" {
		t.Errorf("status after delivery: %+v", st)
	}
}

func TestEventWithoutIDGetsOne(t *testing.T) {
	t.Parallel()
	dst := &destination{}
	b := newBuffer(t, tempDB(t), auditbuffer.To(dst))
	run(t, b)
	write(t, b, "")
	until(t, nil, func() bool { return len(dst.stored()) == 1 })
	if id := dst.stored()[0].ID; !strings.HasPrefix(id, "evt_") {
		t.Errorf("ID = %q", id)
	}
}

// publish is an outbox.Publisher made of a function.
type publish func(context.Context, outbox.Message) error

func (f publish) Publish(ctx context.Context, m outbox.Message) error { return f(ctx, m) }

// What a publisher of your own gets, and what the logger hears of it.
func TestOwnPublisher(t *testing.T) {
	t.Parallel()
	type call struct {
		m        outbox.Message
		deadline bool
	}
	calls := make(chan call, 10)
	var first sync.Once
	to := publish(func(ctx context.Context, m outbox.Message) error {
		var err error
		first.Do(func() { err = errDown })
		_, deadline := ctx.Deadline()
		calls <- call{m, deadline}
		return err
	})
	var log syncBuffer
	clk := clock.NewFake(start)
	b := newBuffer(t, tempDB(t), to, auditbuffer.WithClock(clk),
		auditbuffer.WithSubject("audit.eu"),
		auditbuffer.WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	write(t, b, "a")
	run(t, b)
	until(t, clk, func() bool { return status(t, b).Delivered == 1 })
	c := <-calls
	want, err := json.Marshal(event("a"))
	if err != nil {
		t.Fatal(err)
	}
	if c.m.ID != "a" || c.m.Subject != "audit.eu" || c.m.Type != "item.create" || !bytes.Equal(c.m.Payload, want) || !c.deadline {
		t.Errorf("publisher got %+v", c)
	}
	if !strings.Contains(log.String(), errDown.Error()) {
		t.Errorf("log = %q", log.String())
	}
}

func TestSameIDAgain(t *testing.T) {
	t.Parallel()
	b := newBuffer(t, tempDB(t), auditbuffer.To(&destination{}), auditbuffer.WithMaxEvents(1), auditbuffer.WithReserve(0))
	write(t, b, "a", "a") // the second stores nothing, although the buffer is full
	other := event("a")
	other.Reason = "changed"
	if err := b.Write(t.Context(), other); !errors.Is(err, auditbuffer.ErrDuplicate) {
		t.Errorf("Write = %v, want ErrDuplicate", err)
	}
	if st := status(t, b); st.Pending != 1 || st.Lost != 1 {
		t.Errorf("status: %+v", st)
	}
}

// Full buffer, reserve, gap event and recovery against a destination that is
// down and comes back.
func TestFullReserveGapAndRecovery(t *testing.T) {
	t.Parallel()
	dst := &destination{err: errDown}
	clk := clock.NewFake(start)
	b := newBuffer(t, tempDB(t), auditbuffer.To(dst),
		auditbuffer.WithClock(clk),
		auditbuffer.WithMaxEvents(10),
		auditbuffer.WithReserve(20),
		auditbuffer.WithReserved(func(e audit.Event) bool { return e.Action == "credential.use" }))
	reserved := func(id string) error {
		e := event(id)
		e.Action = "credential.use"
		return b.Write(t.Context(), e)
	}
	var want []string
	for i := range 8 {
		id := fmt.Sprintf("o%d", i)
		write(t, b, id)
		want = append(want, id)
	}
	if st := status(t, b); !st.Full {
		t.Errorf("Full is false with the ordinary share used: %+v", st)
	}
	if err := b.Write(t.Context(), event("lost1")); !errors.Is(err, auditbuffer.ErrFull) {
		t.Fatalf("ordinary write in the reserve = %v, want ErrFull", err)
	}
	clk.Advance(time.Second)
	for _, id := range []string{"r0", "r1"} {
		if err := reserved(id); err != nil {
			t.Fatalf("reserved write %s: %v", id, err)
		}
		want = append(want, id)
	}
	if err := reserved("lost2"); !errors.Is(err, auditbuffer.ErrFull) {
		t.Fatalf("reserved write past the limit = %v, want ErrFull", err)
	}
	if st := status(t, b); st.Pending != 10 || st.Lost != 2 {
		t.Fatalf("status when full: %+v", st)
	}

	run(t, b)
	until(t, nil, func() bool { return status(t, b).LastError != "" })
	dst.fail(nil)
	until(t, clk, func() bool { return len(dst.stored()) >= 11 && status(t, b).Pending == 0 })

	got := dst.stored()
	if len(got) != 11 || !slices.Equal(dst.storedIDs()[:10], want) {
		t.Fatalf("delivered %v, want %v and a gap event", dst.storedIDs(), want)
	}
	gap := got[10]
	if gap.Action != auditbuffer.ActionGap || gap.Outcome != audit.OutcomeFailure || gap.Actor.ID != "auditbuffer" {
		t.Errorf("gap event: %+v", gap)
	}
	if fmt.Sprint(gap.Details["count"]) != "2" ||
		gap.Details["from"] != start.Format(time.RFC3339Nano) ||
		gap.Details["until"] != start.Add(time.Second).Format(time.RFC3339Nano) {
		t.Errorf("gap details: %v", gap.Details)
	}
	if st := status(t, b); st.Full || st.Lost != 2 {
		t.Errorf("status after recovery: %+v", st)
	}
	write(t, b, "after")
	until(t, clk, func() bool { return len(dst.stored()) == 12 })
}

func TestFullByBytes(t *testing.T) {
	t.Parallel()
	b := newBuffer(t, tempDB(t), auditbuffer.To(&destination{}), auditbuffer.WithMaxBytes(1000), auditbuffer.WithReserve(0))
	big := event("big")
	big.Reason = strings.Repeat("x", 2000)
	if err := b.Write(t.Context(), big); !errors.Is(err, auditbuffer.ErrFull) {
		t.Fatalf("Write = %v, want ErrFull", err)
	}
	if st := status(t, b); !st.Full || st.Lost != 1 {
		t.Errorf("status: %+v", st)
	}
	write(t, b, "small") // the gap event goes in first, into the empty buffer
	if st := status(t, b); st.Pending != 2 || st.Full {
		t.Errorf("status: %+v", st)
	}
}

func TestNotStorable(t *testing.T) {
	t.Parallel()
	b := newBuffer(t, tempDB(t), auditbuffer.To(&destination{}))
	e := event("a")
	e.Details = map[string]any{"x": math.NaN()}
	if err := b.Write(t.Context(), e); !errors.Is(err, auditbuffer.ErrNotStored) {
		t.Fatalf("Write = %v, want ErrNotStored", err)
	}
	if st := status(t, b); st.Lost != 1 || st.Pending != 0 || st.Full {
		t.Errorf("status: %+v", st)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := b.Write(ctx, event("b")); !errors.Is(err, context.Canceled) {
		t.Errorf("Write with ended context = %v", err)
	}
	if st := status(t, b); st.Lost != 2 {
		t.Errorf("an ended context does not count as lost: %+v", st)
	}
}

func TestNeverGivesUp(t *testing.T) {
	t.Parallel()
	dst := &destination{err: errDown}
	clk := clock.NewFake(start)
	b := newBuffer(t, tempDB(t), auditbuffer.To(dst), auditbuffer.WithClock(clk))
	write(t, b, "a")
	run(t, b)
	// Past the attempt and age limits an outbox has by default.
	until(t, clk, func() bool { return dst.attempts() > outbox.DefaultMaxAttempts+10 })
	clk.Advance(2 * outbox.DefaultMaxAge)
	n := dst.attempts()
	until(t, clk, func() bool { return dst.attempts() > n+1 })
	if st := status(t, b); st.Pending != 1 || st.Dead != 0 || st.LastError != errDown.Error() {
		t.Fatalf("status: %+v", st)
	}
	dst.fail(nil)
	until(t, clk, func() bool { return len(dst.stored()) == 1 })
}

func TestDuplicateAtDestinationCountsAsDelivered(t *testing.T) {
	t.Parallel()
	chain, err := auditchain.New(t.Context(), tempDB(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := chain.Write(t.Context(), event("a")); err != nil {
		t.Fatal(err)
	}
	b := newBuffer(t, tempDB(t), auditbuffer.To(chain),
		auditbuffer.WithLevel(delivered), auditbuffer.WithDeliveryWait(time.Minute))
	run(t, b)
	write(t, b, "a", "b")
	until(t, nil, func() bool { return status(t, b).Delivered == 2 })
	if st := status(t, b); st.Dead != 0 || st.Pending != 0 || st.LastError != "" {
		t.Errorf("status: %+v", st)
	}
}

func TestRefusedIsDeadAndRequeued(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]error{
		"permanent": backoff.Permanent(errors.New("no such tenant")),
		"invalid":   fmt.Errorf("%w: no action", audit.ErrInvalidEvent),
		"reserved":  fmt.Errorf("%w: pruned", auditchain.ErrReservedAction),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dst := &destination{err: refusal}
			b := newBuffer(t, tempDB(t), auditbuffer.To(dst),
				auditbuffer.WithMaxEvents(2), auditbuffer.WithReserve(0),
				auditbuffer.WithLevel(func(e audit.Event) auditbuffer.Level {
					if e.ID == "a" {
						return auditbuffer.Delivered
					}
					return auditbuffer.Stored
				}),
				auditbuffer.WithDeliveryWait(time.Minute))
			run(t, b)
			err := b.Write(t.Context(), event("a"))
			if !errors.Is(err, auditbuffer.ErrNotDelivered) || !errors.Is(err, auditbuffer.ErrRefused) {
				t.Fatalf("Write = %v, want ErrNotDelivered and ErrRefused", err)
			}
			write(t, b, "b")
			until(t, nil, func() bool { return status(t, b).Dead == 2 })
			// Dead events are kept and count against the limit.
			if err := b.Write(t.Context(), event("c")); !errors.Is(err, auditbuffer.ErrFull) {
				t.Fatalf("Write = %v, want ErrFull", err)
			}
			// Writing a dead event again says the same.
			if err := b.Write(t.Context(), event("a")); !errors.Is(err, auditbuffer.ErrRefused) {
				t.Errorf("Write again = %v, want ErrRefused", err)
			}
			if st := status(t, b); st.Pending != 0 || st.PendingBytes != 0 || st.Dead != 2 {
				t.Errorf("status: %+v", st)
			}
			dst.fail(nil)
			n, err := b.Requeue(t.Context())
			if err != nil || n != 2 {
				t.Fatalf("Requeue = %d, %v", n, err)
			}
			until(t, nil, func() bool { return len(dst.stored()) >= 2 })
			if got := dst.storedIDs()[:2]; !slices.Equal(got, []string{"a", "b"}) {
				t.Errorf("delivered %v", got)
			}
		})
	}
}

func TestDeliveredTimesOutAndKeepsTheEvent(t *testing.T) {
	t.Parallel()
	dst := &destination{}
	clk := clock.NewFake(start)
	b := newBuffer(t, tempDB(t), auditbuffer.To(dst), auditbuffer.WithClock(clk),
		auditbuffer.WithLevel(delivered), auditbuffer.WithDeliveryWait(3*time.Second))
	result := make(chan error, 1)
	// Nothing runs Run, so nothing delivers.
	go func() { result <- b.Write(t.Context(), event("a")) }()
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	clk.Advance(3*time.Second - time.Millisecond)
	select {
	case err := <-result:
		t.Fatalf("Write returned %v before the wait limit", err)
	default:
	}
	clk.Advance(time.Millisecond)
	err := <-result
	if !errors.Is(err, auditbuffer.ErrNotDelivered) || errors.Is(err, auditbuffer.ErrRefused) {
		t.Fatalf("Write = %v, want ErrNotDelivered", err)
	}
	if st := status(t, b); st.Pending != 1 || st.Lost != 0 {
		t.Fatalf("status: %+v", st)
	}

	ctx, cancel := context.WithCancel(t.Context())
	go func() { result <- b.Write(ctx, event("b")) }()
	// The timer of the first write fired, so this one is the second write's.
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-result; !errors.Is(err, auditbuffer.ErrNotDelivered) || !errors.Is(err, context.Canceled) {
		t.Fatalf("Write = %v, want ErrNotDelivered and context.Canceled", err)
	}

	run(t, b)
	until(t, clk, func() bool { return len(dst.stored()) == 2 })
}

// What happens around shutdown, as the Buffer documentation says.
func TestShutdown(t *testing.T) {
	t.Parallel()
	dst := &destination{}
	clk := clock.NewFake(start)
	path := filepath.Join(t.TempDir(), "audit.db")
	db := openDB(t, path)
	b := newBuffer(t, db, auditbuffer.To(dst), auditbuffer.WithClock(clk))
	stop := run(t, b)
	stop()
	write(t, b, "a", "b") // Write does not need Run
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	err := b.Write(t.Context(), event("c"))
	if !errors.Is(err, auditbuffer.ErrNotStored) || !errors.Is(err, sqlitedb.ErrClosed) {
		t.Fatalf("Write after close = %v", err)
	}

	next := newBuffer(t, openDB(t, path), auditbuffer.To(dst), auditbuffer.WithClock(clk))
	run(t, next)
	until(t, clk, func() bool { return len(dst.stored()) == 2 })
	if got := dst.storedIDs(); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("delivered %v", got)
	}
}

// A restart does not wait out the backoff of the process before it.
func TestRestartSendsAtOnce(t *testing.T) {
	t.Parallel()
	dst := &destination{err: errDown}
	clk := clock.NewFake(start)
	db := tempDB(t)
	slow := auditbuffer.WithPolicy(backoff.Policy{Base: time.Hour, Max: time.Hour})
	b := newBuffer(t, db, auditbuffer.To(dst), auditbuffer.WithClock(clk), slow)
	write(t, b, "a")
	stop := run(t, b)
	until(t, nil, func() bool { return status(t, b).LastError != "" })
	stop()
	dst.fail(nil)
	next := newBuffer(t, db, auditbuffer.To(dst), auditbuffer.WithClock(clk), slow)
	run(t, next)
	until(t, nil, func() bool { return len(dst.stored()) == 1 })
}

func TestObserverSeesRefusedWrites(t *testing.T) {
	t.Parallel()
	seen := make(chan auditbuffer.Status, 100)
	b := newBuffer(t, tempDB(t), auditbuffer.To(&destination{err: errDown}),
		auditbuffer.WithClock(clock.NewFake(start)),
		auditbuffer.WithMaxEvents(1), auditbuffer.WithReserve(0),
		auditbuffer.WithObserver(func(st auditbuffer.Status) {
			select {
			case seen <- st:
			default:
			}
		}))
	run(t, b)
	write(t, b, "a")
	if err := b.Write(t.Context(), event("b")); !errors.Is(err, auditbuffer.ErrFull) {
		t.Fatal(err)
	}
	until(t, nil, func() bool {
		select {
		case st := <-seen:
			return st.Lost == 1 && st.Full
		default:
			return false
		}
	})
}

func TestTables(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := tempDB(t)
	if err := auditbuffer.Verify(ctx, db); !errors.Is(err, sqlitedb.ErrTableMissing) {
		t.Fatalf("Verify before New = %v", err)
	}
	name := auditbuffer.WithTable("my_events")
	dst := &destination{}
	b := newBuffer(t, db, auditbuffer.To(dst), name)
	run(t, b)
	write(t, b, "a")
	until(t, nil, func() bool { return len(dst.stored()) == 1 })
	if err := auditbuffer.Verify(ctx, db, name); err != nil {
		t.Errorf("Verify = %v", err)
	}

	schema, err := auditbuffer.SchemaFor(auditbuffer.DefaultTable)
	if err != nil || schema != auditbuffer.Schema {
		t.Errorf("SchemaFor(default) differs from Schema: %v", err)
	}
	if _, err := auditbuffer.SchemaFor("x;y"); !errors.Is(err, auditbuffer.ErrInvalidOption) {
		t.Errorf("SchemaFor = %v", err)
	}
	// An app's own migration runs the SQL itself.
	if _, err := db.Write().ExecContext(ctx, auditbuffer.Schema); err != nil {
		t.Fatal(err)
	}
	if err := auditbuffer.Verify(ctx, db); err != nil {
		t.Errorf("Verify = %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, "DROP TRIGGER audit_outbox_usage_insert"); err != nil {
		t.Fatal(err)
	}
	if err := auditbuffer.Verify(ctx, db); !errors.Is(err, sqlitedb.ErrSchemaMismatch) {
		t.Errorf("Verify without a trigger = %v", err)
	}
}

func TestNewRefusesOtherColumns(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"audit_outbox", "audit_outbox_usage"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			db := tempDB(t)
			if _, err := db.Write().ExecContext(t.Context(), "CREATE TABLE "+table+" (other TEXT)"); err != nil {
				t.Fatal(err)
			}
			_, err := auditbuffer.New(t.Context(), db, auditbuffer.To(&destination{}))
			if !errors.Is(err, sqlitedb.ErrSchemaMismatch) {
				t.Errorf("New = %v, want ErrSchemaMismatch", err)
			}
		})
	}
}

func TestDamagedDatabaseIsKept(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit.db")
	db := openDB(t, path)
	b := newBuffer(t, db, auditbuffer.To(&destination{}))
	for i := range 40 {
		e := event(fmt.Sprintf("e%02d", i))
		e.Reason = strings.Repeat("x", 900)
		if err := b.Write(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const page = 4096
	for i := len(data) / 2 / page * page; i < len(data); i++ {
		data[i] = 0xa5
	}
	if err := os.WriteFile(path, data, 0o600); err != nil { //nolint:gosec // a path under t.TempDir()
		t.Fatal(err)
	}
	damaged, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithSynchronous(sqlitedb.SynchronousFull))
	if err == nil {
		_, err = auditbuffer.New(t.Context(), damaged, auditbuffer.To(&destination{}))
		_ = damaged.Close()
	}
	if err == nil {
		t.Fatal("a damaged database was accepted")
	}
	t.Log(err)
	if fi, err := os.Stat(path); err != nil || fi.Size() < int64(len(data)) {
		t.Errorf("the database was removed or truncated: %v", err)
	}
}
