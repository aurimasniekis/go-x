package auditbuffer

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite" // also the driver of the test databases

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

type commits struct {
	mu sync.Mutex
	n  int
}

func (c *commits) observe(info sqlitedb.TxInfo) {
	if info.Name != "auditbuffer.write" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
}

func (c *commits) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

func internalBuffer(t *testing.T, opts ...sqlitedb.Option) (*Buffer, *sqlitedb.DB) {
	t.Helper()
	opts = append(opts, sqlitedb.WithSynchronous(sqlitedb.SynchronousFull))
	db, err := sqlitedb.Open(t.Context(), filepath.Join(t.TempDir(), "a.db"), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	b, err := New(t.Context(), db, To(&audit.MemorySink{}))
	if err != nil {
		t.Fatal(err)
	}
	return b, db
}

func (b *Buffer) queued() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.queue)
}

// holdWriter takes the only write connection until release is called.
func holdWriter(t *testing.T, db *sqlitedb.DB) (release func()) {
	t.Helper()
	held, free := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- db.Tx(context.Background(), "hold", func(*sqlitedb.Tx) error {
			close(held)
			<-free
			return nil
		})
	}()
	<-held
	return func() {
		close(free)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

func waitQueued(t *testing.T, b *Buffer, n int) {
	t.Helper()
	deadline := time.After(time.Minute)
	for b.queued() != n {
		select {
		case <-deadline:
			t.Fatalf("queued %d writes, want %d", b.queued(), n)
		default:
			runtime.Gosched()
		}
	}
}

// writeAll starts n writes while the writer connection is held, releases it
// once all are queued and waits for them.
func writeAll(t *testing.T, b *Buffer, db *sqlitedb.DB, n int) {
	t.Helper()
	release := holdWriter(t, db)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if err := b.Write(t.Context(), audit.Event{ID: fmt.Sprintf("e%d", i), Action: "a.b"}); err != nil {
				t.Error(err)
			}
		})
	}
	waitQueued(t, b, n)
	release()
	wg.Wait()
}

func TestParallelWritersShareCommits(t *testing.T) {
	t.Parallel()
	var c commits
	b, db := internalBuffer(t, sqlitedb.WithObserver(c.observe))
	writeAll(t, b, db, 20)
	if c.count() != 1 {
		t.Errorf("20 writes took %d commits, want 1", c.count())
	}
	st, err := b.Status(t.Context())
	if err != nil || st.Pending != 20 {
		t.Errorf("Status = %+v, %v", st, err)
	}
}

// More writes than one commit holds hand the lead on.
func TestMoreWritersThanOneCommit(t *testing.T) {
	t.Parallel()
	var c commits
	b, db := internalBuffer(t, sqlitedb.WithObserver(c.observe))
	writeAll(t, b, db, maxCommit+10)
	if c.count() != 2 {
		t.Errorf("%d commits, want 2", c.count())
	}
}

func TestEndedContextLeavesTheQueue(t *testing.T) {
	t.Parallel()
	b, db := internalBuffer(t)
	release := holdWriter(t, db)
	first := make(chan error, 1)
	go func() { first <- b.Write(t.Context(), audit.Event{ID: "first", Action: "a.b"}) }()
	waitQueued(t, b, 1)
	ctx, cancel := context.WithCancel(t.Context())
	second := make(chan error, 1)
	go func() { second <- b.Write(ctx, audit.Event{ID: "second", Action: "a.b"}) }()
	waitQueued(t, b, 2)
	cancel()
	if err := <-second; !errors.Is(err, context.Canceled) {
		t.Errorf("second = %v, want context.Canceled", err)
	}
	release()
	if err := <-first; err != nil {
		t.Errorf("first = %v", err)
	}
	// The write that gave up counts as lost, and this commit records it.
	st, err := b.Status(t.Context())
	if err != nil || st.Lost != 1 || st.Pending != 2 {
		t.Errorf("Status = %+v, %v", st, err)
	}
}

// The page limit stops the database from growing if the counts are wrong.
func TestPageLimit(t *testing.T) {
	t.Parallel()
	b, db := internalBuffer(t)
	b.maxPages = 1 // SQLite keeps at least the current size
	var err error
	for i := 0; err == nil && i < 1000; i++ {
		e := audit.Event{ID: fmt.Sprintf("e%d", i), Action: "a.b", Reason: string(make([]byte, 512))}
		err = b.Write(t.Context(), e)
	}
	if !errors.Is(err, ErrFull) || !sqlitedb.IsFull(err) {
		t.Fatalf("Write = %v, want ErrFull from SQLite", err)
	}
	st, serr := b.Status(t.Context())
	if serr != nil || st.Lost != 1 || !st.Full {
		t.Errorf("Status = %+v, %v", st, serr)
	}
	// The limit is for new events only: recording deliveries, which frees
	// space, must not run into it.
	var limit int64
	if err := db.Write().QueryRowContext(t.Context(), "PRAGMA max_page_count").Scan(&limit); err != nil {
		t.Fatal(err)
	}
	if limit <= 1<<30 {
		t.Errorf("max_page_count is still %d after the write", limit)
	}
}

// cancelHooks holds what the SQL function test_cancel calls, by its argument.
var cancelHooks sync.Map

var registerCancel = sync.OnceFunc(func() {
	sqlite.MustRegisterScalarFunction("test_cancel", 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			hook, _ := cancelHooks.Load(args[0])
			if cancel, ok := hook.(context.CancelFunc); ok {
				cancel()
			}
			return int64(0), nil
		})
})

// The page limit is lifted also when the context ends in the middle.
func TestPageLimitIsResetAfterTheContextEnds(t *testing.T) {
	t.Parallel()
	registerCancel() // before the database opens its connections
	b, db := internalBuffer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelHooks.Store(t.Name(), cancel)
	_, err := db.Write().ExecContext(t.Context(), fmt.Sprintf(
		"CREATE TEMP TRIGGER end_context AFTER INSERT ON audit_outbox BEGIN SELECT test_cancel('%s'); END", t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	req := newRequest()
	req.id, req.action, req.payload = "a", "a.b", []byte("{}")
	var limit int64
	_ = db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		_ = b.store(ctx, tx, time.Now(), []*request{req}, false, &gap{})
		return tx.QueryRowContext(context.WithoutCancel(ctx), "PRAGMA max_page_count").Scan(&limit)
	})
	if ctx.Err() == nil {
		t.Fatal("the context did not end")
	}
	if limit != maxPageCount && limit <= 1<<30 {
		t.Errorf("max_page_count is still %d", limit)
	}
}

func TestPageLimitIsAboveTheLimits(t *testing.T) {
	t.Parallel()
	if got := pageLimit(DefaultMaxEvents, DefaultMaxBytes, 4096); got*4096 < 2*DefaultMaxBytes {
		t.Errorf("pageLimit = %d", got)
	}
}
