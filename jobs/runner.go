package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/ulid"
)

// writeTimeout bounds the statements that record an outcome after the run
// context has ended.
const writeTimeout = 10 * time.Second

// Querier is what Runner.Enqueue needs from a database handle: *sql.DB,
// *sql.Tx, *sql.Conn and the transaction types of sqlitedb all provide it.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type registration struct {
	spec    Spec
	handler Handler
}

// Runner stores, claims and runs jobs. Create it with NewRunner. It is safe
// for concurrent use; see the package documentation for the rules around
// Register and Run.
type Runner struct {
	db  *sql.DB
	cfg config
	gen *ulid.Generator
	// table is the validated name of the jobs table.
	table string

	wake chan struct{}

	mu       sync.Mutex
	handlers map[string]registration
	running  bool
}

// NewRunner returns a Runner over db, which must hold the table created by
// Schema (or SchemaFor, for a table set with WithTable). With SQLite, pass the writer pool (sqlitedb's DB.Write): claiming
// and finishing jobs are writes. It returns an error wrapping
// ErrInvalidOption for a nil db or an option value out of range.
func NewRunner(db *sql.DB, opts ...Option) (*Runner, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	cfg := config{
		clock:           systemClock{},
		table:           DefaultTable,
		concurrency:     DefaultConcurrency,
		pollInterval:    DefaultPollInterval,
		leaseGrace:      DefaultLeaseGrace,
		shutdownTimeout: DefaultShutdownTimeout,
	}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	if cfg.err != nil {
		return nil, cfg.err
	}
	if err := cfg.table.check(); err != nil {
		return nil, err
	}
	if cfg.log == nil {
		cfg.log = slog.New(slog.DiscardHandler)
	}
	return &Runner{
		db:       db,
		cfg:      cfg,
		gen:      ulid.NewGenerator(ulid.WithClock(cfg.clock.Now)),
		table:    string(cfg.table),
		wake:     make(chan struct{}, 1),
		handlers: map[string]registration{},
	}, nil
}

// Register binds kind to h, with the policy spec. It returns an error
// wrapping ErrInvalidOption for an empty kind, a nil handler or a negative
// Spec value, ErrDuplicateKind when kind is taken and ErrRunning once Run has
// started.
func (r *Runner) Register(kind string, spec Spec, h Handler) error {
	if kind == "" || h == nil || spec.MaxAttempts < 0 || spec.Timeout < 0 {
		return fmt.Errorf("%w: register %q", ErrInvalidOption, kind)
	}
	if spec.MaxAttempts == 0 {
		spec.MaxAttempts = DefaultMaxAttempts
	}
	if spec.Timeout == 0 {
		spec.Timeout = DefaultTimeout
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return ErrRunning
	}
	if _, ok := r.handlers[kind]; ok {
		return fmt.Errorf("%w: %q", ErrDuplicateKind, kind)
	}
	r.handlers[kind] = registration{spec: spec, handler: h}
	return nil
}

// Wake makes a running Run look for due jobs now instead of at its next
// poll. Call it after committing a transaction that enqueued a job. It never
// blocks and does nothing when no Run is active or one wake is already
// pending.
func (r *Runner) Wake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Enqueue inserts a job of the given kind. Pass the open transaction of the
// change that caused the job as q, so the job exists only if that change
// commits; a nil q uses the Runner's database. It returns the job's id and
// whether a job was created: with EnqueueOptions.DedupKey, a queued or running
// job of the same kind and key makes it return that job's id and false.
//
// The kind need not be registered in this process: a producer may enqueue
// kinds that another process handles. Its attempt limit is then
// EnqueueOptions.MaxAttempts or DefaultMaxAttempts. Enqueue does not wake the
// Run loop; call Wake after the transaction commits.
//
// It returns an error wrapping ErrInvalidOption for an empty kind or a
// negative MaxAttempts, and the database's error otherwise.
func (r *Runner) Enqueue(ctx context.Context, q Querier, kind string, payload []byte, opts EnqueueOptions) (id string, created bool, err error) {
	if kind == "" || opts.MaxAttempts < 0 {
		return "", false, fmt.Errorf("%w: enqueue %q", ErrInvalidOption, kind)
	}
	if q == nil {
		q = r.db
	}
	now := r.cfg.clock.Now()
	runAt := opts.RunAt
	if runAt.IsZero() {
		runAt = now
	}
	maxAttempts := opts.MaxAttempts
	if maxAttempts == 0 {
		r.mu.Lock()
		maxAttempts = r.handlers[kind].spec.MaxAttempts
		r.mu.Unlock()
	}
	if maxAttempts == 0 {
		maxAttempts = DefaultMaxAttempts
	}
	if payload == nil {
		payload = []byte{}
	}
	var dedup sql.NullString
	if opts.DedupKey != "" {
		dedup = sql.NullString{String: opts.DedupKey, Valid: true}
	}

	// A conflicting job can finish between the insert and the lookup of its
	// id, which frees the key again: try once more.
	for range 2 {
		id = r.newID()
		res, err := q.ExecContext(ctx, r.sql(`INSERT INTO {jobs}
(id, kind, payload, state, attempts, max_attempts, run_at, dedup_key, correlation_id, created_at, updated_at)
VALUES (?, ?, ?, 'queued', 0, ?, ?, ?, ?, ?, ?)
ON CONFLICT (kind, dedup_key) WHERE dedup_key IS NOT NULL AND state IN ('queued', 'running') DO NOTHING`),
			id, kind, payload, maxAttempts, millis(runAt), dedup, opts.CorrelationID, millis(now), millis(now))
		if err != nil {
			return "", false, fmt.Errorf("jobs: enqueue %s: %w", kind, err)
		}
		if n, err := res.RowsAffected(); err == nil && n > 0 {
			return id, true, nil
		}
		var existing string
		err = q.QueryRowContext(ctx, r.sql(`SELECT id FROM {jobs}
WHERE kind = ? AND dedup_key = ? AND state IN ('queued', 'running')`), kind, opts.DedupKey).Scan(&existing)
		switch {
		case err == nil:
			return existing, false, nil
		case errors.Is(err, sql.ErrNoRows):
			continue
		default:
			return "", false, fmt.Errorf("jobs: enqueue %s: look up duplicate: %w", kind, err)
		}
	}
	return "", false, fmt.Errorf("jobs: enqueue %s: %w", kind, errKeyChurn)
}

// Get returns the stored state of the job with the given id. It returns
// ErrNotFound for an unknown id.
func (r *Runner) Get(ctx context.Context, id string) (Info, error) {
	var (
		info                            Info
		state                           string
		payload                         []byte
		runAt, created, updated         int64
		lease                           sql.NullInt64
		dedup                           sql.NullString
		correlation, lastError, jobKind string
	)
	err := r.db.QueryRowContext(ctx, r.sql(`SELECT id, kind, payload, state, attempts, max_attempts, run_at, lease_expires_at,
dedup_key, correlation_id, last_error, created_at, updated_at FROM {jobs} WHERE id = ?`), id).Scan(
		&info.ID, &jobKind, &payload, &state, &info.Attempt, &info.MaxAttempts, &runAt, &lease,
		&dedup, &correlation, &lastError, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Info{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return Info{}, fmt.Errorf("jobs: get %s: %w", id, err)
	}
	info.Kind, info.Payload, info.State = jobKind, payload, State(state)
	info.CorrelationID, info.LastError, info.DedupKey = correlation, lastError, dedup.String
	info.RunAt, info.CreatedAt, info.UpdatedAt = fromMillis(runAt), fromMillis(created), fromMillis(updated)
	if lease.Valid {
		info.LeaseUntil = fromMillis(lease.Int64)
	}
	return info, nil
}

// Purge deletes succeeded and failed jobs that last changed more than
// olderThan ago and returns how many it deleted. Queued and running jobs
// are never deleted. Run it from Periodic to keep the table small.
func (r *Runner) Purge(ctx context.Context, olderThan time.Duration) (int64, error) {
	cutoff := millis(r.cfg.clock.Now().Add(-olderThan))
	res, err := r.db.ExecContext(ctx, r.sql(`DELETE FROM {jobs} WHERE state IN ('succeeded', 'failed') AND updated_at < ?`), cutoff)
	if err != nil {
		return 0, fmt.Errorf("jobs: purge: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ReleaseOrphanedLeases handles running jobs whose lease has expired, the
// ones a crashed or stalled worker left behind: a job with attempts left is
// queued again, due now, and one without is failed. It returns how many jobs
// it queued and how many it failed; if the second statement fails it returns
// the counts of what was already done together with the error. It reports one EventReleased per queued
// job and one EventFailed (Err: lease expired) per failed job, each with the
// job's ID and Kind set. Run does this on every poll, so calling it is only
// needed for a Runner that never runs, such as a cleanup command.
func (r *Runner) ReleaseOrphanedLeases(ctx context.Context) (requeued, failed int64, err error) {
	now := millis(r.cfg.clock.Now())
	failedJobs, err := r.releaseLeases(ctx, `UPDATE {jobs} SET state = 'failed', lease_expires_at = NULL, last_error = ?, updated_at = ?
WHERE state = 'running' AND lease_expires_at <= ? AND attempts >= max_attempts RETURNING id, kind`, now)
	if err != nil {
		return 0, 0, err
	}
	requeuedJobs, err := r.releaseLeases(ctx, `UPDATE {jobs} SET state = 'queued', run_at = ?, lease_expires_at = NULL, last_error = ?, updated_at = ?
WHERE state = 'running' AND lease_expires_at <= ? AND attempts < max_attempts RETURNING id, kind`, now, true)
	failed, requeued = int64(len(failedJobs)), int64(len(requeuedJobs))
	// The statements commit one by one, so report what the first one did
	// even when the second one failed.
	if requeued+failed > 0 {
		r.log().Warn("jobs: released orphaned leases", slog.Int64("requeued", requeued), slog.Int64("failed", failed))
	}
	for i := range failedJobs {
		r.observe(Event{Type: EventFailed, Job: failedJobs[i], Err: errLeaseExpired})
	}
	for i := range requeuedJobs {
		r.observe(Event{Type: EventReleased, Job: requeuedJobs[i], Err: errLeaseExpired})
	}
	return requeued, failed, err
}

// releaseLeases runs one of ReleaseOrphanedLeases' statements and returns the
// id and kind of every job it changed. The placeholders are, in order: the
// new run_at (only when requeue is the last argument), the error text, the
// update time and the lease cutoff.
func (r *Runner) releaseLeases(ctx context.Context, query string, now int64, requeue ...bool) ([]Job, error) {
	query = r.sql(query)
	args := []any{errLeaseExpired.Error(), now, now}
	if len(requeue) > 0 {
		args = []any{now, errLeaseExpired.Error(), now, now}
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("jobs: release leases: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Job
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.ID, &j.Kind); err != nil {
			return out, fmt.Errorf("jobs: release leases: %w", err)
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("jobs: release leases: %w", err)
	}
	return out, nil
}

// Run claims due jobs of the registered kinds and runs their handlers, up to
// WithConcurrency at a time, until ctx ends. It looks for work every
// WithPollInterval and whenever Wake is called or a handler finishes. On
// shutdown it stops claiming, waits for running handlers (WithShutdownTimeout,
// then cancels them) and returns nil; it returns only after every handler has
// returned, so a handler that ignores its context blocks Run, even with
// WithShutdownTimeout(0). It returns ErrNoHandlers when nothing
// is registered and ErrRunning when a Run is already active; database errors
// while polling are logged and retried at the next poll.
func (r *Runner) Run(ctx context.Context) error {
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return ErrRunning
	}
	if len(r.handlers) == 0 {
		r.mu.Unlock()
		return ErrNoHandlers
	}
	r.running = true
	handlers := maps.Clone(r.handlers)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
	}()

	claimSQL, claimArgs := r.claimQuery(handlers)

	// Handlers outlive ctx during the shutdown grace period.
	hctx, cancelHandlers := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelHandlers()
	var cut bool
	var cutMu sync.Mutex
	isCut := func() bool { cutMu.Lock(); defer cutMu.Unlock(); return cut }

	var wg sync.WaitGroup
	sem := make(chan struct{}, r.cfg.concurrency)
	freed := make(chan struct{}, 1)

	releaseDue := true
	for ctx.Err() == nil {
		// Expired leases only matter once per poll, not on every wake-up.
		if releaseDue {
			if _, _, err := r.ReleaseOrphanedLeases(ctx); err != nil && ctx.Err() == nil {
				r.log().Error("jobs: release leases", slog.Any("error", err))
			}
		}
		releaseDue = false
	fill:
		for ctx.Err() == nil {
			select {
			case sem <- struct{}{}:
			default:
				break fill
			}
			job, ok, err := r.claim(ctx, claimSQL, claimArgs)
			if err != nil || !ok {
				<-sem
				if err != nil && ctx.Err() == nil {
					r.log().Error("jobs: claim", slog.Any("error", err))
				}
				break fill
			}
			wg.Go(func() {
				// Deferred, so a handler that ends its goroutine with
				// runtime.Goexit still frees its slot.
				defer func() {
					<-sem
					select {
					case freed <- struct{}{}:
					default:
					}
				}()
				r.execute(hctx, handlers[job.Kind], job, isCut)
			})
		}
		select {
		case <-ctx.Done():
		case <-r.wake:
		case <-freed:
		case <-r.cfg.clock.After(r.cfg.pollInterval):
			releaseDue = true
		}
	}

	// Shutdown: give handlers their grace period, then cancel them.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	timer := r.cfg.clock.After(r.cfg.shutdownTimeout)
	if r.cfg.shutdownTimeout == 0 {
		timer = nil
		cutMu.Lock()
		cut = true
		cutMu.Unlock()
		cancelHandlers()
	}
	select {
	case <-done:
	case <-timer:
		cutMu.Lock()
		cut = true
		cutMu.Unlock()
		cancelHandlers()
		<-done
	}
	return nil
}

// claimQuery builds the statement that claims one due job of a registered
// kind, giving it a lease of the kind's timeout plus the grace.
func (r *Runner) claimQuery(handlers map[string]registration) (string, []any) {
	kinds := slices.Sorted(maps.Keys(handlers))
	var lease strings.Builder
	var args []any
	lease.WriteString("CASE kind")
	for _, k := range kinds {
		lease.WriteString(" WHEN ? THEN ?")
		args = append(args, k, int64((handlers[k].spec.Timeout+r.cfg.leaseGrace)/time.Millisecond))
	}
	lease.WriteString(" END")
	in := strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")
	q := "UPDATE " + r.table + " SET state = 'running', attempts = attempts + 1, " +
		"lease_expires_at = ? + " + lease.String() + ", updated_at = ? " +
		"WHERE state = 'queued' AND id = (SELECT id FROM " + r.table + " WHERE state = 'queued' AND run_at <= ? AND kind IN (" + in + ") " +
		"ORDER BY run_at, id LIMIT 1) " +
		"RETURNING id, kind, payload, attempts, max_attempts, correlation_id, run_at, created_at"
	// Placeholders appear in the order: lease base, CASE pairs, updated_at,
	// cutoff, kinds. The time values are filled in by claim.
	return q, args
}

func (r *Runner) claim(ctx context.Context, query string, caseArgs []any) (Job, bool, error) {
	if err := ctx.Err(); err != nil {
		return Job{}, false, fmt.Errorf("jobs: claim: %w", err)
	}
	// Once started, the claim is not abandoned halfway: a statement that
	// committed but whose row was never read would leave a running job
	// without a worker until its lease expires.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	now := millis(r.cfg.clock.Now())
	args := make([]any, 0, len(caseArgs)+8)
	args = append(args, now)
	args = append(args, caseArgs...)
	args = append(args, now, now)
	for i := 0; i < len(caseArgs); i += 2 {
		args = append(args, caseArgs[i])
	}
	var (
		j                   Job
		runAt, createdAt    int64
		payload             []byte
		correlation, kindOf string
	)
	err := r.db.QueryRowContext(ctx, query, args...).Scan(&j.ID, &kindOf, &payload, &j.Attempt, &j.MaxAttempts, &correlation, &runAt, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, fmt.Errorf("jobs: claim: %w", err)
	}
	j.Kind, j.Payload, j.CorrelationID = kindOf, payload, correlation
	j.RunAt, j.CreatedAt = fromMillis(runAt), fromMillis(createdAt)
	return j, true, nil
}

// execute runs one claimed job and records the outcome.
func (r *Runner) execute(hctx context.Context, reg registration, job Job, cut func() bool) {
	log := r.log().With(slog.String("job_id", job.ID), slog.String("kind", job.Kind), slog.Int("attempt", job.Attempt))
	r.observe(Event{Type: EventStarted, Job: job})
	start := r.cfg.clock.Now()
	err := r.call(hctx, reg, job, log)
	took := r.cfg.clock.Now().Sub(start)

	wctx, cancel := context.WithTimeout(context.WithoutCancel(hctx), writeTimeout)
	defer cancel()
	now := r.cfg.clock.Now()
	switch {
	case err == nil:
		r.finish(wctx, job, took, `UPDATE {jobs} SET state = 'succeeded', lease_expires_at = NULL, last_error = '', updated_at = ?
WHERE id = ? AND state = 'running' AND attempts = ?`, Event{Type: EventSucceeded, Job: job, Duration: took}, millis(now), job.ID, job.Attempt)
	case cut() && hctx.Err() != nil && errors.Is(err, context.Canceled):
		// Cut off by shutdown: queue it again without using up the attempt.
		// Any other error, Permanent included, is handled as usual.
		r.finish(wctx, job, took, `UPDATE {jobs} SET state = 'queued', attempts = attempts - 1, run_at = ?, lease_expires_at = NULL, last_error = ?, updated_at = ?
WHERE id = ? AND state = 'running' AND attempts = ?`, Event{Type: EventReleased, Job: job, Err: err, Duration: took},
			millis(now), err.Error(), millis(now), job.ID, job.Attempt)
	case backoff.IsPermanent(err) || job.Attempt >= job.MaxAttempts:
		log.Error("jobs: job failed", slog.Any("error", err), slog.Bool("permanent", backoff.IsPermanent(err)))
		r.finish(wctx, job, took, `UPDATE {jobs} SET state = 'failed', lease_expires_at = NULL, last_error = ?, updated_at = ?
WHERE id = ? AND state = 'running' AND attempts = ?`, Event{Type: EventFailed, Job: job, Err: err, Duration: took},
			err.Error(), millis(now), job.ID, job.Attempt)
	default:
		delay, ok := backoff.RequestedDelay(err)
		if !ok {
			delay = r.cfg.backoff.Delay(job.Attempt, nil)
		}
		retryAt := now.Add(delay)
		log.Warn("jobs: attempt failed, will retry", slog.Any("error", err), slog.Time("retry_at", retryAt))
		r.finish(wctx, job, took, `UPDATE {jobs} SET state = 'queued', run_at = ?, lease_expires_at = NULL, last_error = ?, updated_at = ?
WHERE id = ? AND state = 'running' AND attempts = ?`, Event{Type: EventRetry, Job: job, Err: err, Duration: took, RetryAt: retryAt.UTC()},
			millis(retryAt), err.Error(), millis(now), job.ID, job.Attempt)
	}
}

// call runs the handler under the kind's timeout and turns a panic into an
// error.
func (r *Runner) call(hctx context.Context, reg registration, job Job, log *slog.Logger) (err error) {
	ctx, cancel := context.WithTimeout(hctx, reg.spec.Timeout)
	defer cancel()
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%w: %v", ErrPanic, v)
			log.Error("jobs: handler panicked", slog.Any("panic", v), slog.String("stack", string(debug.Stack())))
			r.observe(Event{Type: EventPanic, Job: job, Err: err})
		}
	}()
	return reg.handler(ctx, job)
}

// finish writes an outcome and reports it. The statement is guarded by the
// attempt number, so a result for a lease that was released and claimed again
// is dropped.
func (r *Runner) finish(ctx context.Context, job Job, took time.Duration, query string, ev Event, args ...any) {
	res, err := r.db.ExecContext(ctx, r.sql(query), args...)
	if err != nil {
		r.log().Error("jobs: record outcome", slog.String("job_id", job.ID), slog.Any("error", err))
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		r.log().Warn("jobs: lease lost, result discarded", slog.String("job_id", job.ID), slog.Int("attempt", job.Attempt))
		r.observe(Event{Type: EventLeaseLost, Job: job, Duration: took})
		return
	}
	r.observe(ev)
}

func (r *Runner) observe(e Event) {
	if r.cfg.observer == nil {
		return
	}
	defer func() {
		if v := recover(); v != nil {
			r.log().Error("jobs: observer panicked", slog.Any("panic", v))
		}
	}()
	r.cfg.observer.Observe(e)
}

func (r *Runner) log() *slog.Logger { return r.cfg.log }

func millis(t time.Time) int64 { return sqlitedb.Millis(t) }

func fromMillis(n int64) time.Time { return sqlitedb.FromMillis(n) }

var (
	errKeyChurn     = errors.New("dedup key kept changing state")
	errLeaseExpired = errors.New("lease expired")
)

// sql fills the table name into a statement written with {jobs}.
func (r *Runner) sql(q string) string { return strings.ReplaceAll(q, "{jobs}", r.table) }

// newID returns the id of a new job: the WithIDFunc function's result, or
// "job_" and a lowercase ULID.
func (r *Runner) newID() string {
	if r.cfg.idFunc != nil {
		return r.cfg.idFunc()
	}
	return ulid.NewIDWith[idKind](r.gen).String()
}
