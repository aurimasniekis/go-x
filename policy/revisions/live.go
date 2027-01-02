package revisions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/policy/live"
)

const (
	// maxReportCheck is how often, at least, [Live.Run] looks for something
	// new to report.
	maxReportCheck = time.Second
	// reportTimeout is the longest one report of a [Live] may take.
	reportTimeout = 10 * time.Second
	// loadGrace is how much longer than the wait of a Client a load may take.
	loadGrace = 10 * time.Second
)

// Source is where a [Live] gets its document and reports about it: a *[Store]
// in the process that has the database, a *[Client] in every other one. Both
// functions must return when ctx is done. A load error for which
// errors.Is(err, [ErrUnchanged]) is true confirms the held document, also when
// it joins that with another error: a Source of your own must not join them.
type Source interface {
	// Loader returns [Store.Load] of name, or what behaves like it.
	Loader(name string) func(ctx context.Context, have Head) (Revision, Head, error)
	// Report takes what this process says about a document.
	Report(ctx context.Context, f Follower) error
}

var (
	_ Source = (*Store)(nil)
	_ Source = (*Client)(nil)
)

// Loader returns [Store.Load] of name, with the signature of [Client.Loader].
func (s *Store) Loader(name string) func(ctx context.Context, have Head) (Revision, Head, error) {
	return func(ctx context.Context, have Head) (Revision, Head, error) { return s.Load(ctx, name, have) }
}

// Target is what acts on the document of a [Live], such as a gateway. Both
// functions are required and must be safe for concurrent use: several Live
// values may share one Target. Neither may block for long.
//
// A decision can be under way while Invalidate runs: made from what
// [live.Value.Get] returned before, and recorded only after Invalidate
// returned. Nothing here sees it, so the Target must: make it again, or count
// it in Pending. One way is a generation number that Invalidate raises: read it
// before Get, and record the decision only if it is still the same, under the
// lock that Invalidate raises it with.
//
// Until Invalidate returns, the new revision is not reported as applied, and
// no later revision is passed to it. If it never returns, or calls
// runtime.Goexit, that revision is never reported as applied. A panic in
// Invalidate or Pending is not recovered and ends the process, before the
// revision or the count at hand is reported. A Pending that never returns stops
// the reports and keeps [Live.Run] from returning; one that calls
// runtime.Goexit ends the reports without a word. Either way nothing newer is
// reported.
type Target struct {
	// Invalidate makes everything that was decided under an older revision be
	// decided again. It is called after [live.Value.Get] returns the new
	// revision and before the revision counts as applied. It may return before
	// that work is done, if Pending counts what is left.
	Invalidate func()
	// Pending is how much work still runs under a decision made before the
	// latest Invalidate. Return 0 if nothing outlives a decision. It must not
	// be negative.
	Pending func() int
}

// LiveOption configures [NewLive].
type LiveOption func(*liveConfig) error

type liveConfig struct {
	value     []live.Option
	clock     clock.Clock
	id        string
	noReports bool
	interval  time.Duration
	log       *slog.Logger
}

// WithFollowerID sets the [Follower.ID] of this process, of the same form as
// [Draft.Name]. It is required unless the source is a *[Client], whose server
// knows the ID, or [WithoutReports] is given: a process with the database that
// forgets to report itself would let [Convergence.Done] say done while it
// still serves the old revision. With a Client, leave it out: the server
// refuses a report under another ID than its own.
func WithFollowerID(id string) LiveOption {
	return func(c *liveConfig) error {
		c.id = id
		return checkID(id)
	}
}

// WithoutReports turns reports off, for an application that never asks
// [Store.Converged] and has no followers table.
func WithoutReports() LiveOption {
	return func(c *liveConfig) error {
		c.noReports = true
		return nil
	}
}

// WithReportInterval sets the longest time between two reports, while they
// succeed. It must be positive and below the maximum age. Default: a quarter
// of the maximum age.
func WithReportInterval(d time.Duration) LiveOption {
	return func(c *liveConfig) error {
		if d <= 0 {
			return fmt.Errorf("%w: report interval must be positive", ErrInvalidOption)
		}
		c.interval = d
		return nil
	}
}

// WithValueOptions passes options to [live.New], such as live.WithMaxAge and
// live.WithInterval. Nil options are ignored. The clock is set with
// [WithLiveClock] instead: a live.WithClock given here is overridden.
func WithValueOptions(opts ...live.Option) LiveOption {
	return func(c *liveConfig) error {
		for _, o := range opts {
			if o != nil {
				c.value = append(c.value, o)
			}
		}
		return nil
	}
}

// WithLiveClock sets the clock of the value and of the reports. The default is
// clock.System(). A nil clock is invalid.
func WithLiveClock(cl clock.Clock) LiveOption {
	return func(c *liveConfig) error {
		if cl == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}
		c.clock = cl
		return nil
	}
}

// WithLiveLogger logs when reports start to fail and when they work again.
// The logged error is the source's own and may name hosts. By default, and
// with nil, nothing is logged.
func WithLiveLogger(l *slog.Logger) LiveOption {
	return func(c *liveConfig) error {
		if l != nil {
			c.log = l
		}
		return nil
	}
}

// Live keeps the active revision of one document compiled and fresh in this
// process, and reports it once the [Target] has been told about it. Make it
// with [NewLive]; the zero value is not usable. It is safe for concurrent use.
//
// Until [Live.Run] runs, a loaded revision can be served but is not reported.
//
// The order is fixed: load and compile, swap the value, [Target.Invalidate],
// count the revision as applied, report it. A report therefore never names a
// revision that the Target was not told about.
type Live[T any] struct {
	name    string
	source  Source
	compile func(ctx context.Context, name string, content []byte) (T, error)
	cfg     liveConfig
	value   *live.Value[T]
	running atomic.Bool
	// applies wakes the reports after a revision was applied.
	applies chan struct{}

	mu      sync.Mutex
	applied Head
}

// NewLive returns the live value of the document name. It loads nothing.
//
// compile turns a document into what readers get. It runs before an activation
// ([Live.Validate]) and after every load, since whoever can write the database
// can skip the first, so it must be safe for concurrent use. It is not called
// for a document that is empty or only white space: that is refused, so that a
// lost field cannot become "no rules". A load whose compile fails or panics
// changes nothing: the old revision is served until its maximum age, then
// [live.Value.Get] refuses. A panic during a load is recovered by policy/live.
//
// The error wraps [ErrInvalidOption]: a nil source or compile, an invalid
// name, no [WithFollowerID] although the source is not a *[Client], a maximum
// age above [MaxFollowerAge] unless [WithoutReports] is given, a report
// interval not below the maximum age, a [WithWait] of a Client that is too
// long, or an option that policy/live refuses.
//
// For a Client with a [WithWait], the load timeout (live.WithLoadTimeout) is
// the wait plus 10 seconds unless [WithValueOptions] sets one, which must be
// longer than the wait; that is not checked. Twice the wait plus the load
// interval (live.WithInterval) must be below the maximum age, or a value that
// is only waiting for news goes stale. With the default interval, a quarter of
// the maximum age, that is checked; with one of your own, whose length cannot
// be seen here, only that twice the wait is below the maximum age.
func NewLive[T any](source Source, name string,
	compile func(ctx context.Context, name string, content []byte) (T, error),
	opts ...LiveOption,
) (*Live[T], error) {
	c := liveConfig{clock: clock.System(), log: slog.New(slog.DiscardHandler)}
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o(&c); err != nil {
			return nil, err
		}
	}
	if err := checkName(name); err != nil {
		return nil, err
	}
	client, isClient := source.(*Client)
	store, isStore := source.(*Store)
	switch {
	case source == nil || (isClient && client == nil) || (isStore && store == nil):
		return nil, fmt.Errorf("%w: nil source", ErrInvalidOption)
	case compile == nil:
		return nil, fmt.Errorf("%w: nil compile", ErrInvalidOption)
	case c.id == "" && !c.noReports && !isClient:
		return nil, fmt.Errorf("%w: a source that is not a Client needs WithFollowerID or WithoutReports", ErrInvalidOption)
	}
	l := &Live[T]{name: name, source: source, compile: compile, applies: make(chan struct{}, 1)}
	var valueOpts []live.Option
	wait := time.Duration(0)
	if isClient {
		wait = client.wait
	}
	if wait > 0 {
		// First, so that one of the caller wins.
		valueOpts = append(valueOpts, live.WithLoadTimeout(min(wait, math.MaxInt64-loadGrace)+loadGrace))
	}
	valueOpts = append(append(valueOpts, c.value...), live.WithClock(c.clock))
	value, err := live.New(l.loader(), valueOpts...)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidOption, err)
	}
	maxAge := value.MaxAge()
	if c.interval == 0 {
		c.interval = max(maxAge/4, 1)
	}
	switch {
	case c.interval >= maxAge:
		return nil, fmt.Errorf("%w: report interval is not below the maximum age", ErrInvalidOption)
	case !c.noReports && maxAge > MaxFollowerAge:
		return nil, fmt.Errorf("%w: maximum age is above MaxFollowerAge", ErrInvalidOption)
	}
	if wait > 0 {
		// What a value can age by: a wait, the interval, and another wait.
		var interval time.Duration // unknown, but above 0
		if defaultInterval(l.loader(), valueOpts) {
			interval = maxAge / 4
		}
		if wait >= maxAge-wait-interval {
			return nil, fmt.Errorf("%w: twice the WithWait plus the load interval is not below the maximum age",
				ErrInvalidOption)
		}
	}
	l.cfg, l.value = c, value
	return l, nil
}

// defaultInterval reports whether opts, which live.New takes, leave the load
// interval at its default. policy/live does not say, but it refuses an interval
// of 0 that no later option replaces.
func defaultInterval[T any](load live.Loader[T], opts []live.Option) bool {
	_, err := live.New(load, append([]live.Option{live.WithInterval(0)}, opts...)...)
	return err != nil
}

// Value is the value that readers use. Use its Get, GetFresh, Kick, Status and
// MaxAge. Do not call its Run: [Live.Run] does. A callback added with its
// OnChange must not block: it can keep [Target.Invalidate] from ever being
// called. The Revision of a snapshot is
// the [Head.Digest] of the document it was compiled from, and its Sequence the
// [Head.Sequence].
func (l *Live[T]) Value() *live.Value[T] { return l.value }

// Validate is the [Validator] for an activation of this document: the same
// check that a load makes. It refuses any other name with an error wrapping
// [ErrInvalidOption]; otherwise it returns nil, the error of compile, or an
// error for an empty document. A panic in compile is not recovered here.
func (l *Live[T]) Validate(ctx context.Context, name string, content []byte) error {
	if name != l.name {
		return fmt.Errorf("%w: validator of another document", ErrInvalidOption)
	}
	_, err := l.check(ctx, content)
	return err
}

// Applied is the newest head the [Target] has been told about, the zero Head
// before the first. Only Name, Sequence and Digest are set.
func (l *Live[T]) Applied() Head {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.applied
}

// Run loads, applies and reports until ctx is done, and then returns an error
// wrapping ctx.Err(). Failed loads and reports do not stop it. It may be called
// once; a second call, or a t without both functions, is an error wrapping
// [ErrInvalidOption]. A call of t.Invalidate that is under way when ctx ends
// is not waited for. The reports are: Run does not return while a call of
// t.Pending, or a Report of a source that ignores its context, is under way.
//
// It reports at once, and after that when a revision was applied, when Pending
// reaches or leaves 0, when the error changes, and at the report interval. All
// but an applied revision are noticed within a second. A failed report is
// retried with backoff, and each one is canceled after 10 seconds.
//
// [Follower.Error] is one of three fixed texts, so that no detail of a document
// or a host leaves the process: "the active revision was refused" (empty, or
// refused by compile), "the source went back", and for everything else, a
// panic in compile included, "the revision could not be confirmed". The error
// itself is in the [live.Status] of [Live.Value].
func (l *Live[T]) Run(ctx context.Context, t Target) error {
	if t.Invalidate == nil || t.Pending == nil {
		return fmt.Errorf("revisions: run %q: %w: incomplete target", l.name, ErrInvalidOption)
	}
	if !l.running.CompareAndSwap(false, true) {
		return fmt.Errorf("revisions: run %q: %w: called twice", l.name, ErrInvalidOption)
	}
	stop := l.value.OnChange(func(s live.Snapshot[T]) {
		// The order matters: a report must never claim what the target has not
		// heard of. Not deferred, so that a call that does not return applies
		// nothing.
		t.Invalidate()
		l.setApplied(Head{Name: l.name, Digest: s.Revision, Sequence: s.Sequence})
		select {
		case l.applies <- struct{}{}:
		default:
		}
	})
	defer stop()
	var reports sync.WaitGroup
	if !l.cfg.noReports {
		reports.Go(func() { l.report(ctx, t) })
	}
	defer reports.Wait()
	if err := l.value.Run(ctx); err != nil {
		return fmt.Errorf("revisions: run %q: %w", l.name, err)
	}
	return nil
}

// loader makes the loader of the value. The Value never calls it concurrently.
func (l *Live[T]) loader() live.Loader[T] {
	fetch := l.source.Loader(l.name)
	var held Head // of the snapshot the Value holds
	return func(ctx context.Context, have uint64) (live.Snapshot[T], error) {
		var none live.Snapshot[T]
		var known Head
		if have > 0 && held.Sequence == have {
			known = held
		}
		r, head, err := fetch(ctx, known)
		if errors.Is(err, ErrUnchanged) && known.Sequence > 0 {
			return none, live.ErrUnchanged // not wrapped
		}
		if err != nil {
			return none, err
		}
		v, err := l.check(ctx, r.Content)
		if err != nil {
			return none, fmt.Errorf("revisions: %q number %d: %w: %w", l.name, head.Number, ErrInvalidDocument, err)
		}
		// The Value takes a higher sequence and refuses anything else that
		// differs. Remember only what it takes, or the next load would confirm
		// a document it does not hold.
		if head.Sequence > have {
			held = head
		}
		return live.Snapshot[T]{Value: v, Revision: head.Digest, Sequence: head.Sequence}, nil
	}
}

var errEmptyDocument = errors.New("revisions: the document is empty")

// check is what decides both an activation and a load.
func (l *Live[T]) check(ctx context.Context, content []byte) (T, error) {
	if len(bytes.TrimSpace(content)) == 0 {
		var zero T
		return zero, errEmptyDocument
	}
	return l.compile(ctx, l.name, content)
}

func (l *Live[T]) setApplied(h Head) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.applied = h
}

// follower is what this process has to say now.
func (l *Live[T]) follower(t Target) Follower {
	// Applied before Pending: the other way round, a revision applied between
	// the two would be reported with the count of the one before it.
	h := l.Applied()
	pending := t.Pending()
	return Follower{
		ID: l.cfg.id, Name: l.name, Sequence: h.Sequence, Digest: h.Digest,
		Pending: pending, MaxAge: l.value.MaxAge(), Error: problem(l.value.Status().LastError),
	}
}

// problem is the text of a report. It never holds that of err.
func problem(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrInvalidDocument):
		return "the active revision was refused"
	case errors.Is(err, ErrRegressed), errors.Is(err, live.ErrSequenceRegressed),
		errors.Is(err, live.ErrRevisionConflict):
		return "the source went back"
	default:
		return "the revision could not be confirmed"
	}
}

func (l *Live[T]) report(ctx context.Context, t Target) {
	check := min(l.cfg.interval, maxReportCheck)
	retry := backoff.Policy{Base: check, Max: l.cfg.interval, Jitter: 0.5}
	var (
		sent     Follower // the last report that was taken
		at       time.Time
		failures int
	)
	for {
		f := l.follower(t)
		start := l.cfg.clock.Now()
		if start.Before(at) {
			// The clock was set back: the age of the last report is unknown.
			at = time.Time{}
		}
		due := failures > 0 || at.IsZero() || start.Sub(at) >= l.cfg.interval ||
			f.Sequence != sent.Sequence || f.Digest != sent.Digest || f.Error != sent.Error ||
			(f.Pending == 0) != (sent.Pending == 0)
		var delay time.Duration
		if due {
			err := l.send(ctx, f)
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				if failures++; failures == 1 {
					l.cfg.log.WarnContext(ctx, "revisions: report failed", "name", l.name, "error", err)
				}
				delay = retry.Delay(failures, nil)
			default:
				if failures > 0 {
					l.cfg.log.InfoContext(ctx, "revisions: report works again", "name", l.name)
				}
				failures, sent, at = 0, f, start
				delay = check
			}
		} else {
			delay = min(check, l.cfg.interval-start.Sub(at))
		}
		select {
		case <-ctx.Done():
			return
		case <-l.applies:
		case <-l.cfg.clock.After(delay):
		}
	}
}

func (l *Live[T]) send(ctx context.Context, f Follower) error {
	ctx, cancel := context.WithTimeout(ctx, reportTimeout)
	defer cancel()
	return l.source.Report(ctx, f)
}
