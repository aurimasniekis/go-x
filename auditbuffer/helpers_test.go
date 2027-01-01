package auditbuffer_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite" // the driver of the test databases

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditbuffer"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

var start = time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)

var errDown = errors.New("destination is down")

// syncBuffer is a bytes.Buffer that goroutines may share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// destination is a fake remote audit store.
type destination struct {
	mu     sync.Mutex
	err    error // returned instead of storing
	calls  int
	events []audit.Event
	ids    map[string]bool
}

// Write drops an ID it has already.
func (d *destination) Write(_ context.Context, e audit.Event) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	if d.err != nil {
		return d.err
	}
	if d.ids == nil {
		d.ids = map[string]bool{}
	}
	if !d.ids[e.ID] {
		d.ids[e.ID] = true
		d.events = append(d.events, e)
	}
	return nil
}

func (d *destination) fail(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.err = err
}

func (d *destination) attempts() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func (d *destination) stored() []audit.Event {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]audit.Event(nil), d.events...)
}

func (d *destination) storedIDs() []string {
	var ids []string
	events := d.stored()
	for i := range events {
		ids = append(ids, events[i].ID)
	}
	return ids
}

func openDB(tb testing.TB, path string, opts ...sqlitedb.Option) *sqlitedb.DB {
	tb.Helper()
	opts = append([]sqlitedb.Option{sqlitedb.WithSynchronous(sqlitedb.SynchronousFull)}, opts...)
	db, err := sqlitedb.Open(context.Background(), path, opts...)
	if err != nil {
		tb.Fatalf("open: %v", err)
	}
	tb.Cleanup(func() {
		if err := db.Close(); err != nil {
			tb.Errorf("close: %v", err)
		}
	})
	return db
}

func tempDB(tb testing.TB) *sqlitedb.DB {
	tb.Helper()
	return openDB(tb, filepath.Join(tb.TempDir(), "audit.db"))
}

func newBuffer(tb testing.TB, db *sqlitedb.DB, to outbox.Publisher, opts ...auditbuffer.Option) *auditbuffer.Buffer {
	tb.Helper()
	b, err := auditbuffer.New(context.Background(), db, to, opts...)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}
	return b
}

// run starts b.Run and returns a function that stops it and waits. It is also
// stopped at the end of the test.
func run(tb testing.TB, b *auditbuffer.Buffer) (stop func()) {
	tb.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			tb.Errorf("Run = %v, want context.Canceled", err)
		}
	})
	tb.Cleanup(stop)
	return stop
}

// until waits for ok, advancing clk (which may be nil) by a minute each time
// it is not. It gives up after a real minute.
func until(tb testing.TB, clk *clock.Fake, ok func() bool) {
	tb.Helper()
	deadline := time.After(time.Minute)
	for !ok() {
		select {
		case <-deadline:
			tb.Fatal("condition was never met")
		default:
		}
		if clk != nil {
			clk.Advance(time.Minute)
		}
		runtime.Gosched()
	}
}

func status(tb testing.TB, b *auditbuffer.Buffer) auditbuffer.Status {
	tb.Helper()
	st, err := b.Status(context.Background())
	if err != nil {
		tb.Fatalf("Status: %v", err)
	}
	return st
}

func event(id string) audit.Event {
	return audit.Event{ID: id, Time: start, Action: "item.create", Outcome: audit.OutcomeSuccess}
}

func write(tb testing.TB, b *auditbuffer.Buffer, ids ...string) {
	tb.Helper()
	for _, id := range ids {
		if err := b.Write(context.Background(), event(id)); err != nil {
			tb.Fatalf("Write(%s): %v", id, err)
		}
	}
}
