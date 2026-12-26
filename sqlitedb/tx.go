package sqlitedb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"
)

// Busy retry backoff: the delay before attempt n+1 is a random duration in
// [d/2, d] with d = retryBase << (n-1), capped at retryMax.
const (
	retryBase = 10 * time.Millisecond
	retryMax  = time.Second
)

// TxInfo describes a finished [DB.Tx] or [DB.ReadTx] call. Observers set
// with [WithObserver] receive it.
type TxInfo struct {
	// Name is the name passed to Tx or ReadTx.
	Name string
	// ReadOnly is true for ReadTx.
	ReadOnly bool
	// Attempts is how many times the transaction was started (1 without a
	// busy retry).
	Attempts int
	// Wait is the time spent getting a connection and starting the
	// transaction, summed over all attempts. For Tx it includes waiting for
	// the write lock.
	Wait time.Duration
	// Held is the longest time one attempt held its transaction open, from
	// BEGIN returning to the end of COMMIT or ROLLBACK. For Tx this is how
	// long the write lock was held, the number to keep short. Zero when no
	// attempt got that far.
	Held time.Duration
	// Total is the duration of the whole call, retries and backoff included.
	Total time.Duration
	// Err is the error the call returned, nil on success.
	Err error
}

// Tx is one attempt of a transaction run by [DB.Tx] or [DB.ReadTx]. Its
// query methods have the signatures of *sql.Tx, so it satisfies the usual
// DBTX interface of generated query code (sqlc and similar).
//
// A Tx is valid only inside the function it was passed to and is not safe
// for concurrent use: SQLite runs one statement per connection at a time.
// Calling [DB.Tx] on the same DB from inside fn (a nested write
// transaction) waits for the writer connection that fn itself holds, so it
// blocks until ctx ends; use the Tx you were given instead.
//
// Close every [sql.Rows] the transaction opens before fn returns (defer
// rows.Close()): the transaction cannot end while a result set is open, so
// an unclosed one hangs Tx, holds the writer and makes [DB.Close] time out.
// Never run BEGIN, COMMIT, ROLLBACK or SAVEPOINT release statements that end
// the transaction through it.
type Tx struct {
	conn        *sql.Conn
	name        string
	now         time.Time
	readOnly    bool
	afterCommit []func()
	observe     func(query string)
}

// ExecContext runs a statement that returns no rows inside the transaction.
func (t *Tx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	t.report(query)
	return t.conn.ExecContext(ctx, query, args...) //nolint:wrapcheck // same contract as *sql.Tx
}

// QueryContext runs a query inside the transaction.
func (t *Tx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	t.report(query)
	return t.conn.QueryContext(ctx, query, args...) //nolint:wrapcheck // same contract as *sql.Tx
}

// QueryRowContext runs a query that returns at most one row inside the
// transaction. Errors are deferred to the returned row's Scan.
func (t *Tx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	t.report(query)
	return t.conn.QueryRowContext(ctx, query, args...)
}

// PrepareContext prepares a statement for use inside the transaction. Close
// it before the transaction function returns.
func (t *Tx) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	t.report(query)
	return t.conn.PrepareContext(ctx, query) //nolint:wrapcheck // same contract as *sql.Tx
}

// report tells the read observer ([WithReadObserver]) about a statement of a
// read transaction.
func (t *Tx) report(query string) {
	if t.observe != nil {
		t.observe(query)
	}
}

// Name returns the name passed to Tx or ReadTx.
func (t *Tx) Name() string { return t.name }

// ReadOnly reports whether the transaction runs on the reader pool.
func (t *Tx) ReadOnly() bool { return t.readOnly }

// Now returns the transaction's timestamp: the clock ([WithNow]) read once
// per attempt, after the transaction started (for [DB.Tx], after the write
// lock was acquired, so timestamps of committed writes never go backwards
// between transactions on a steady clock). It is in UTC, truncated to whole
// microseconds; [Tx.NowMillis] truncates it further to milliseconds.
func (t *Tx) Now() time.Time { return t.now }

// NowMillis returns [Tx.Now] as Unix milliseconds, the form to store in
// INTEGER *_at columns.
func (t *Tx) NowMillis() int64 { return Millis(t.now) }

// NowMicros returns [Tx.Now] as Unix microseconds.
//
// Deprecated: go-x stores times as INTEGER milliseconds; use [Tx.NowMillis].
func (t *Tx) NowMicros() int64 { return Micros(t.now) }

// AfterCommit registers fn to run after the transaction commits, for side
// effects that must not happen unless the data is durable (publishing an
// event, waking a worker). Hooks run in registration order on the calling
// goroutine, after observers, before Tx returns nil. Hooks of attempts that
// failed or were retried never run, and none run when Tx returns an error.
func (t *Tx) AfterCommit(fn func()) {
	if fn != nil {
		t.afterCommit = append(t.afterCommit, fn)
	}
}

// Tx runs fn inside a write transaction on the writer connection and commits
// it when fn returns nil. The transaction starts with BEGIN IMMEDIATE, so it
// holds the write lock from the start and never fails half-way with a lock
// upgrade error. name identifies the transaction to observers
// ([WithObserver]) and test guards; it may be empty.
//
// When an attempt fails with SQLITE_BUSY ([IsBusy]) at BEGIN, inside fn or at
// COMMIT, Tx rolls it back, waits a jittered backoff and runs fn again, up to
// [WithMaxAttempts] times. fn must therefore be safe to run more than once
// and should touch only the database: no network calls, file writes or
// waits, which would also hold the write lock for longer.
//
// If fn returns an error, Tx rolls back and returns that error unchanged (a
// busy error is returned once the attempts run out). Other failures are
// wrapped: getting the connection, BEGIN and COMMIT. If ctx is done before
// the commit, Tx rolls back and returns an error wrapping ctx's cause. Once
// the commit has started, ctx no longer stops it: Tx reports the commit's own
// result. If fn panics, Tx rolls back and re-panics. On success the
// [Tx.AfterCommit] hooks run before Tx returns.
//
// Tx panics if fn is nil.
func (db *DB) Tx(ctx context.Context, name string, fn func(*Tx) error) error {
	return db.run(ctx, name, false, fn)
}

// ReadTx runs fn inside a read transaction on the reader pool, so that every
// statement in fn sees the same snapshot of the database. Writes inside fn
// fail. Errors, retries, observers, hooks and panics behave as for [DB.Tx];
// the transaction is rolled back instead of committed (there is nothing to
// commit), and AfterCommit hooks run when fn and the end of the transaction
// succeed.
//
// ReadTx panics if fn is nil.
func (db *DB) ReadTx(ctx context.Context, name string, fn func(*Tx) error) error {
	return db.run(ctx, name, true, fn)
}

func (db *DB) run(ctx context.Context, name string, readOnly bool, fn func(*Tx) error) error {
	if fn == nil {
		panic("sqlitedb: nil transaction function")
	}
	info := TxInfo{Name: name, ReadOnly: readOnly}
	start := time.Now()
	var (
		hooks []func()
		err   error
	)
	for attempt := 1; ; attempt++ {
		info.Attempts = attempt
		var r attemptResult
		r, err = db.attempt(ctx, name, readOnly, fn)
		info.Wait += r.wait
		info.Held = max(info.Held, r.held)
		hooks = r.hooks
		if err == nil || !IsBusy(err) || attempt >= db.cfg.maxAttempts || ctx.Err() != nil {
			break
		}
		if db.onRetry != nil {
			db.onRetry(name, attempt, err)
		}
		if serr := db.sleep(ctx, retryDelay(attempt)); serr != nil {
			err = fmt.Errorf("%w (retrying after: %w)", serr, err)
			break
		}
	}
	info.Total = time.Since(start)
	info.Err = err
	if !readOnly {
		db.health.Observe(err)
	}
	for _, o := range db.cfg.observers {
		o(info)
	}
	if err != nil {
		return err
	}
	for _, h := range hooks {
		h()
	}
	return nil
}

type attemptResult struct {
	hooks []func()
	wait  time.Duration
	held  time.Duration
}

func (db *DB) attempt(ctx context.Context, name string, readOnly bool, fn func(*Tx) error) (res attemptResult, err error) {
	pool, begin := db.write, "BEGIN IMMEDIATE"
	if readOnly {
		pool, begin = db.read, "BEGIN"
	}
	if err := db.begin(); err != nil {
		return res, fmt.Errorf("sqlitedb: tx %q: %w", name, err)
	}
	defer db.end()
	t0 := time.Now()
	if !readOnly {
		db.queued.Add(1)
	}
	dequeue := sync.OnceFunc(func() {
		if !readOnly {
			db.queued.Add(-1)
		}
	})
	defer dequeue()
	conn, err := pool.Conn(ctx)
	if err != nil {
		res.wait = time.Since(t0)
		return res, fmt.Errorf("sqlitedb: tx %q: connection: %w", name, err)
	}
	defer func() { _ = conn.Close() }()
	_, err = conn.ExecContext(ctx, begin)
	dequeue()
	if err != nil {
		// The driver can report ctx's error although BEGIN took effect, so
		// the connection must not go back to the pool without a rollback.
		rollback(ctx, conn)
		res.wait = time.Since(t0)
		return res, fmt.Errorf("sqlitedb: tx %q: begin: %w", name, err)
	}
	locked := time.Now()
	res.wait = locked.Sub(t0)

	tx := &Tx{conn: conn, name: name, readOnly: readOnly, now: FromMicros(Micros(db.cfg.now()))}
	if readOnly {
		tx.observe = db.cfg.readObserver
	}
	finished := false
	defer func() {
		if !finished { // fn panicked
			rollback(ctx, conn)
		}
	}()
	err = fn(tx)
	finished = true
	if err == nil && ctx.Err() != nil {
		err = fmt.Errorf("sqlitedb: tx %q: %w", name, context.Cause(ctx))
	}
	if err == nil && db.beforeCommit != nil {
		if ferr := db.beforeCommit(name); ferr != nil {
			err = fmt.Errorf("sqlitedb: tx %q: commit: %w", name, ferr)
		}
	}
	if err != nil {
		rollback(ctx, conn)
		res.held = time.Since(locked)
		return res, err
	}
	end := "COMMIT"
	if readOnly {
		end = "ROLLBACK"
	}
	// Not cancelable: the driver can report ctx's error although the
	// statement took effect, which would report a committed write as failed.
	if _, cerr := conn.ExecContext(context.WithoutCancel(ctx), end); cerr != nil {
		rollback(ctx, conn)
		res.held = time.Since(locked)
		return res, fmt.Errorf("sqlitedb: tx %q: %s: %w", name, end, cerr)
	}
	res.held = time.Since(locked)
	res.hooks = tx.afterCommit
	return res, nil
}

// rollback ends the transaction on conn even when ctx is done. If that fails
// for any reason other than "no transaction is active" (SQLite may already
// have rolled back), the connection is discarded so that the pool never hands
// out a connection stuck inside a transaction.
func rollback(ctx context.Context, conn *sql.Conn) {
	_, err := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
	if err == nil || hasMessage(err, "no transaction is active") {
		return
	}
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}

func retryDelay(attempt int) time.Duration {
	d := retryMax
	if shift := attempt - 1; shift < 10 {
		d = min(retryBase<<shift, retryMax)
	}
	half := d / 2
	return half + rand.N(half+1) //nolint:gosec // jitter, not security
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx) //nolint:wrapcheck // wrapped by the caller
	case <-t.C:
		return nil
	}
}
