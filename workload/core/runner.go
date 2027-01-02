package workload

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// Runner starts workloads on one platform. Create it with [New]. It is safe for
// concurrent use and starts no goroutines of its own; each Workload has some
// until it is closed.
type Runner struct{ c *runner }

type runner struct {
	config

	platform isolation.Platform
	binaries bootstrap.BinaryProvider
	access   Access

	mu         sync.Mutex // guards what follows
	generation int64
	live       map[key]bool         // starting or not yet closed
	checked    map[string]time.Time // successful preflights by profile
}

type key struct {
	id         string
	generation int64
}

// New returns a Runner that starts workloads on p, with the helper binary of b
// and the grants of a. It does no I/O and returns [ErrInvalidOption] for a nil
// argument or an option it cannot use.
func New(p isolation.Platform, b bootstrap.BinaryProvider, a Access, opts ...Option) (*Runner, error) {
	if p == nil || b == nil || a == nil {
		return nil, invalidOption("the platform, the binaries and the access are required")
	}
	c := config{
		preflightTTL: DefaultPreflightTTL, revokeTimeout: DefaultRevokeTimeout,
		now: time.Now, log: slog.New(slog.DiscardHandler),
	}
	for _, o := range opts {
		if o == nil {
			return nil, invalidOption("nil option")
		}
		if err := o(&c); err != nil {
			return nil, err
		}
	}
	return &Runner{&runner{
		config: c, platform: p, binaries: b, access: a,
		live: map[key]bool{}, checked: map[string]time.Time{},
	}}, nil
}

// Format implements [fmt.Formatter]. It shows nothing of what the Runner holds.
func (r Runner) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, "workload.Runner") }

// Validate checks s and then the platform with the profile that s would run
// under. It always asks the platform, which may create throwaway objects for
// that, and does not call the Access: a policy name is checked only by
// [Runner.Start].
//
// It returns [ErrInvalidSpec], or the error of the platform's Validate with the
// report; a refusal is an *isolation.RefusedError.
func (r *Runner) Validate(ctx context.Context, s Spec) (isolation.Report, error) {
	s = s.clone()
	profile, err := s.check(r.c.profile)
	if err != nil {
		return isolation.Report{}, err
	}
	report, err := r.c.platform.Validate(ctx, cloneProfile(profile))
	r.remember(profile, err == nil)
	if err != nil {
		return report, fmt.Errorf("workload: validate: %w", err)
	}
	return report, nil
}

// Start starts the workload that s describes and returns it running. It does,
// in this order: check s, check the platform, ask the Access for a grant, build
// the trust files and the configuration of the helper binary, prepare the
// workload, start it.
//
// A step that fails, a panic or a context that ends revokes the grant first
// and then removes what was made; a panic goes on to the caller. It returns
// [ErrInvalidSpec], [ErrInvalidGrant], the error of the Access, or the error of
// the platform, with *isolation.RefusedError for a refusal. When revoking
// failed too, the error also matches [ErrRevoke] and names the ID and the
// generation: nothing tries again, and the grant lasts until it expires, or for
// ever when Grant.Expires is zero.
//
// The Workload has to be closed, also after it exited.
func (r *Runner) Start(ctx context.Context, s Spec) (_ *Workload, err error) {
	s = s.clone()
	profile, err := s.check(r.c.profile)
	if err != nil {
		return nil, err
	}
	if s.ID == "" {
		s.ID = "wl-" + strings.ToLower(rand.Text())
	}
	if err := r.preflight(ctx, profile); err != nil {
		return nil, err
	}
	if err := alive(ctx); err != nil {
		return nil, err
	}

	a := &pending{r: r, key: key{s.ID, r.next()}}
	r.hold(a.key)
	// Deferred, so that it also runs when a step panics.
	defer func() {
		if !a.done {
			err = a.undo(ctx, err)
		}
	}()

	grant, gerr := r.c.access.Grant(ctx, Start{Spec: s.clone(), Generation: a.key.generation})
	a.lease = &lease{
		revoke: grant.Revoke, renew: grant.Renew, token: grant.Token, expires: grant.Expires,
		timeout: r.c.revokeTimeout, now: r.c.now,
		log: r.c.log.With("workload", a.key.id, "generation", a.key.generation),
	}
	if gerr != nil {
		return nil, scrub(fmt.Errorf("workload: grant: %w", gerr), grant.Token)
	}
	if err := alive(ctx); err != nil {
		return nil, err
	}
	launch, err := r.launch(s, a.key.generation, grant, cloneProfile(profile), a.lease.gatewayToken)
	if err != nil {
		return nil, err
	}

	a.preparing = true
	in, perr := r.c.platform.Prepare(ctx, launch)
	a.preparing = false
	if perr != nil {
		return nil, r.platformError(profile, "prepare", perr, a.lease.secrets())
	}
	a.instance = in
	if err := alive(ctx); err != nil {
		return nil, err
	}
	if err := in.Start(ctx); err != nil {
		return nil, r.platformError(profile, "start", err, a.lease.secrets())
	}
	if err := alive(ctx); err != nil {
		return nil, err
	}
	a.done = true
	return r.watch(in, a.key, a.lease), nil //nolint:contextcheck // the watcher outlives the context of Start
}

func alive(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("workload: start: %w", err)
	}
	return nil
}

func (r *Runner) platformError(profile isolation.Profile, step string, err error, secrets []string) error {
	// What passed before may not pass now.
	if errors.Is(err, isolation.ErrRefused) {
		r.remember(profile, false)
	}
	return scrub(fmt.Errorf("workload: %s: %w", step, err), secrets...)
}

// pending is a start under way.
type pending struct {
	r         *Runner
	key       key
	lease     *lease
	instance  isolation.Instance
	preparing bool // Prepare was called and has not returned
	done      bool
}

// undo revokes the grant and then removes what was made. cause is nil when the
// start panicked.
func (a *pending) undo(ctx context.Context, cause error) error {
	defer a.r.drop(a.key)
	var failed []error
	if a.lease != nil {
		failed = append(failed, a.lease.end(ctx))
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.r.c.revokeTimeout)
	defer cancel()
	switch {
	case a.instance != nil:
		if err := a.instance.Close(cleanup); err != nil {
			failed = append(failed, fmt.Errorf("workload: remove: %w", err))
		}
	case a.preparing:
		// Prepare panicked, so nobody knows what it left: sweep this
		// generation and no other.
		_, err := a.r.c.platform.Sweep(cleanup, func(id string, generation int64) bool {
			return id != a.key.id || generation != a.key.generation
		})
		if err != nil {
			failed = append(failed, fmt.Errorf("workload: remove: %w", err))
		}
	}
	var secrets []string
	if a.lease != nil {
		secrets = a.lease.secrets()
	}
	left := scrub(errors.Join(failed...), secrets...)
	if left == nil {
		return cause
	}
	// A failed start has no handle: say which one this was.
	a.r.c.log.Error("workload: the cleanup of a start failed",
		"workload", a.key.id, "generation", a.key.generation, "error", left)
	if cause == nil { // the start panicked
		return left
	}
	return fmt.Errorf("%w; cleanup of workload %q generation %d: %w", cause, a.key.id, a.key.generation, left)
}

// Sweep removes what earlier processes left on the platform. keep says what
// else still runs; the workloads that this Runner is starting or has not yet
// closed are kept whatever it says. It returns the number of workload
// generations removed.
//
// Sweep revokes nothing: a Runner knows nothing of the grants of another
// process. keep sees each leftover, so an application that stored its grants
// can revoke one before it returns false; otherwise the grant lasts until it
// expires.
//
// It returns [ErrInvalidOption] for a nil keep, and the error of the platform.
func (r *Runner) Sweep(ctx context.Context, keep func(id string, generation int64) bool) (int, error) {
	if keep == nil {
		return 0, invalidOption("Sweep needs keep")
	}
	n, err := r.c.platform.Sweep(ctx, func(id string, generation int64) bool {
		r.c.mu.Lock()
		mine := r.c.live[key{id, generation}]
		r.c.mu.Unlock()
		return mine || keep(id, generation)
	})
	if err != nil {
		return n, fmt.Errorf("workload: sweep: %w", err)
	}
	return n, nil
}

// next returns a generation: the time in milliseconds, and always more than the
// one before.
func (r *Runner) next() int64 {
	now := r.c.now().UnixMilli()
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	r.c.generation = max(now, r.c.generation+1)
	return r.c.generation
}

func (r *Runner) hold(k key) {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	r.c.live[k] = true
}

func (r *Runner) drop(k key) {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	delete(r.c.live, k)
}

// maxProfiles bounds the remembered preflights.
const maxProfiles = 64

// profileKey is the same for profiles that demand the same.
func profileKey(p isolation.Profile) string {
	var waived []string
	for g := range p.Waive {
		waived = append(waived, string(g))
	}
	slices.Sort(waived)
	states := slices.Clone(p.AllowStates)
	slices.Sort(states)
	return fmt.Sprintf("%q %q", waived, states)
}

func (r *Runner) remember(p isolation.Profile, passed bool) {
	k, now := profileKey(p), r.c.now()
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	if !passed {
		delete(r.c.checked, k)
		return
	}
	if len(r.c.checked) >= maxProfiles {
		clear(r.c.checked)
	}
	r.c.checked[k] = now
}

func (r *Runner) preflight(ctx context.Context, p isolation.Profile) error {
	now := r.c.now()
	r.c.mu.Lock()
	at, ok := r.c.checked[profileKey(p)]
	r.c.mu.Unlock()
	if ok && now.Sub(at) < r.c.preflightTTL && !now.Before(at) {
		return nil
	}
	_, err := r.c.platform.Validate(ctx, cloneProfile(p))
	r.remember(p, err == nil)
	if err != nil {
		return fmt.Errorf("workload: preflight: %w", err)
	}
	return nil
}
