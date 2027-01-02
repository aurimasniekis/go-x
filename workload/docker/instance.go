package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// instance is a prepared workload.
type instance struct {
	p      *Platform
	key    workload
	box    *sandbox
	pf     *preflight
	ports  []uint16
	dns    bool
	report isolation.Report

	// with calls its argument with the context of the instance, which ends when
	// the instance is closed. work does so in a goroutine of tasks, and stop
	// in one with the context of the attempts to stop a broken workload, which
	// ends only when the workload is removed.
	with    func(func(context.Context))
	work    func(func(context.Context))
	stop    func(func(context.Context))
	end     context.CancelFunc
	endStop context.CancelFunc
	ended   <-chan struct{}
	tasks   sync.WaitGroup

	op       sync.Mutex // one Start or Close at a time
	starting sync.Mutex // held while the process is started or stopped

	mu      sync.Mutex // guards what follows
	asked   bool       // the engine is, or was, asked to start the workload
	started bool       // and answered that it did
	closing bool       // the objects are being removed
	closed  bool
	reason  error // why the isolation broke
	broken  chan struct{}
	done    chan struct{} // closed when Wait can return
	code    int
	waitErr error
}

func newInstance(p *Platform, key workload, s *sandbox, pf *preflight, ports []uint16) *instance {
	// The instance outlives the context of Prepare.
	life, end := context.WithCancel(context.Background())
	stopping, endStop := context.WithCancel(context.Background())
	in := &instance{
		p: p, key: key, box: s, pf: pf, ports: ports, dns: true,
		end: end, endStop: endStop, ended: life.Done(), broken: make(chan struct{}), done: make(chan struct{}),
	}
	in.with = func(call func(context.Context)) { call(life) }
	in.work = func(task func(context.Context)) { in.tasks.Go(func() { task(life) }) }
	in.stop = func(task func(context.Context)) { in.tasks.Go(func() { task(stopping) }) }
	return in
}

func (in *instance) ending() bool {
	select {
	case <-in.ended:
		return true
	default:
		return false
	}
}

// drain waits for the goroutines of the instance, which have been told to end,
// but no longer than a call of the engine may take.
func (in *instance) drain() {
	ended := make(chan struct{})
	go func() {
		in.tasks.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-in.p.clock.After(in.p.callTimeout):
	}
}

// Report implements [isolation.Instance].
func (in *instance) Report() isolation.Report {
	r := in.report
	r.Findings = slices.Clone(r.Findings)
	for i := range r.Findings {
		r.Findings[i].Evidence = slices.Clone(r.Findings[i].Evidence)
		r.Findings[i].Probes = slices.Clone(r.Findings[i].Probes)
	}
	r.Waivers = slices.Clone(r.Waivers)
	return r
}

// Start reads the workload's objects back and probes again, and then starts the
// workload.
func (in *instance) Start(ctx context.Context) error {
	in.op.Lock()
	defer in.op.Unlock()
	in.mu.Lock()
	again := in.started || in.closed
	in.mu.Unlock()
	if again {
		return fmt.Errorf("%w: the workload was started or closed", ErrState)
	}
	if err := in.start(ctx); err != nil {
		if derr := in.discard(ctx); derr != nil {
			// The engine may have started it, also where the answer says
			// otherwise or got lost.
			if in.wasAsked() {
				in.breakWith("the start failed and the workload could not be removed")
			}
			return fmt.Errorf("%w; cleanup: %w", err, derr)
		}
		return err
	}
	return nil
}

func (in *instance) refuse(g isolation.Guarantee, reason string) error {
	return violations{{Guarantee: g, Reason: reason, Remedy: "prepare the workload again"}}.refuse(in.pf.engine.String())
}

// brokenBy returns the refusal for a workload that broke, if it did.
func (in *instance) brokenBy() error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.reason == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", in.refuse(isolation.FailsClosed, "the isolation broke"), in.reason)
}

func (in *instance) start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("docker: start: %w", err)
	}
	if err := in.brokenBy(); err != nil {
		return err
	}
	e, err := in.p.current(ctx)
	if err != nil {
		return err
	}
	if e.identity() != in.pf.engine.identity() {
		return in.refuse(isolation.VerifiedFirst, "the engine is not the one that was checked")
	}
	v, _, err := in.p.readBack(ctx, in.box, unstarted)
	if err != nil {
		return err
	}
	if err := v.refuse(e.String()); err != nil {
		return err
	}
	out, err := in.check(ctx)
	if err != nil {
		return err
	}
	f := findings{}
	f.probed(out)
	accepted := waivers(in.report)
	if v := in.p.reached(f, isolation.Profile{Waive: accepted}, in.box.mode); len(v) > 0 {
		return v.refuse(in.pf.engine.String())
	}
	for g, shown := range f {
		if _, waived := accepted[g]; shown.missing && !waived {
			return in.refuse(g, "the probe before the start failed")
		}
	}

	in.starting.Lock()
	defer in.starting.Unlock()
	if err := in.brokenBy(); err != nil {
		return err
	}
	if err := in.startOwn(ctx); err != nil {
		return err
	}
	holder, err := in.p.inspect(ctx, in.box.holderID)
	if err != nil {
		return err
	}
	unchanged := onlyLoopback(holder)
	if in.box.mode == viaRelay {
		unchanged = slices.Equal(networks(holder), []string{in.box.network})
	}
	if !unchanged {
		return in.refuse(isolation.FixedNetwork, "a network was attached while the workload started")
	}
	if err := in.brokenBy(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("docker: start: %w", err)
	}
	in.work(in.await)
	return nil
}

// startOwn starts the workload's container, which nobody else may have
// started. The caller holds starting.
func (in *instance) startOwn(ctx context.Context) error {
	// The probe took its time: a process that has run and ended since the
	// read-back would be run again.
	c, err := in.p.inspect(ctx, in.box.workloadID)
	if err != nil {
		return err
	}
	if c.State.Status != "created" {
		return in.startedElsewhere()
	}
	// Noted before the engine is asked: the watch may find the workload
	// running before the answer arrives.
	in.mu.Lock()
	in.asked = true
	in.mu.Unlock()
	err = in.p.startContainer(ctx, in.box.workloadID)
	// The engine's answer for a container that runs already.
	if isStatus(err, http.StatusNotModified) {
		return in.startedElsewhere()
	}
	if err != nil {
		return err
	}
	in.mu.Lock()
	in.started = true
	in.mu.Unlock()
	return nil
}

// startedElsewhere breaks a workload that somebody else started and returns
// the refusal.
func (in *instance) startedElsewhere() error {
	in.breakWith(foreignStart)
	return in.brokenBy()
}

// await waits for the end of the workload.
func (in *instance) await(ctx context.Context) {
	code, err := in.p.wait(ctx, in.box.workloadID)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		in.breakWith("the engine no longer answers for the workload")
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	// A broken workload is finished by whoever stops it.
	if in.reason == nil {
		in.finishLocked(code, nil)
	}
}

func (in *instance) finishLocked(code int, err error) {
	select {
	case <-in.done:
	default:
		in.code, in.waitErr = code, err
		close(in.done)
	}
}

func (in *instance) finished() bool {
	select {
	case <-in.done:
		return true
	default:
		return false
	}
}

// Wait implements [isolation.Instance].
func (in *instance) Wait(ctx context.Context) (int, error) {
	select {
	case <-in.done:
	case <-ctx.Done():
		return 0, fmt.Errorf("docker: wait: %w", ctx.Err())
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.code, in.waitErr
}

// Broken implements [isolation.Instance].
func (in *instance) Broken() <-chan struct{} { return in.broken }

// breakWith closes Broken and stops the workload in the background. It does
// neither, and returns false, while the instance is removing its objects.
func (in *instance) breakWith(why string) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.closing {
		return false
	}
	if in.closed || in.finished() || in.reason != nil || in.ending() {
		return true
	}
	// The engine may be another one than the preflight saw.
	in.p.forget()
	reason := fmt.Errorf("%w: %s", isolation.ErrBroken, clean(why))
	in.reason = reason
	close(in.broken)
	in.p.log.Warn("docker: isolation broken", "workload", in.key.id, "generation", in.key.generation, "reason", clean(why))
	in.stop(func(ctx context.Context) { in.stopBroken(ctx, reason) })
	return true
}

// stopAttempts is how often stopping a broken workload is tried before
// [isolation.Instance] Wait says that it is not confirmed. The attempts go on
// after that.
const stopAttempts = 3

// stopPolicy is the wait between the attempts.
func stopPolicy() backoff.Policy { return backoff.Policy{Base: time.Second, Max: 30 * time.Second} }

// afterStart waits for a start that is under way. None begins later: the
// reason of the break is set.
func (in *instance) afterStart() {
	in.starting.Lock()
	defer in.starting.Unlock() //nolint:gocritic // taking the lock is the wait
}

// stopBroken kills the workload until it has stopped or the instance is
// closed.
func (in *instance) stopBroken(ctx context.Context, reason error) {
	in.afterStart()
	for attempt := 1; ; attempt++ {
		code, err := in.kill(ctx)
		in.mu.Lock()
		switch {
		case err == nil:
			in.finishLocked(code, reason)
		case attempt >= stopAttempts || ctx.Err() != nil:
			in.finishLocked(-1, fmt.Errorf("%w: %w: %w", reason, isolation.ErrStopUnconfirmed, err))
		}
		in.mu.Unlock()
		if err == nil {
			if attempt > stopAttempts {
				in.p.log.Info("docker: the broken workload is stopped now", "workload", in.key.id)
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-in.p.clock.After(stopPolicy().Delay(attempt, nil)):
		}
	}
}

// kill kills the workload and reports the exit code once it does not run.
func (in *instance) kill(ctx context.Context) (int, error) {
	// The inspection says whether it worked.
	_ = in.p.api.signal(ctx, "/containers/"+in.box.workloadID+"/kill")
	c, err := in.p.inspect(ctx, in.box.workloadID)
	switch {
	case isStatus(err, http.StatusNotFound):
		return 0, nil
	case err != nil:
		return 0, err
	case c.State.Running:
		return 0, &EngineError{Op: "kill", Message: "the workload still runs"}
	}
	return c.State.ExitCode, nil
}

// FollowLogs implements [isolation.LogFollower]: it writes the output so far
// and then what comes, until the workload has ended, and reads the output once
// more then, for what the stream did not bring. It writes at most
// [WithLogLimit] bytes and then returns [ErrTooLarge]. The engine keeps one
// file of [WithEngineLogSize] for the workload: what it rotated away before it
// was read is not seen, and nothing says so. It returns [ErrState] before
// Start, after Close, and when a Close ends it before it could tell that the
// output is complete.
func (in *instance) FollowLogs(ctx context.Context, stdout, stderr io.Writer) error {
	in.mu.Lock()
	closed, started := in.closed, in.started
	in.mu.Unlock()
	switch {
	case closed:
		return fmt.Errorf("%w: the instance is closed", ErrState)
	case !started:
		return fmt.Errorf("%w: the workload has not been started", ErrState)
	}
	err := in.p.follow(ctx, in.box.workloadID, stdout, stderr, in.p.logLimit)
	if err != nil && ctx.Err() == nil && !errors.Is(err, ErrTooLarge) && in.removed() {
		return fmt.Errorf("%w: the instance was closed while its output was followed: %w", ErrState, err)
	}
	return err
}

// removed reports whether the objects are gone or going.
func (in *instance) removed() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.closing || in.closed
}

// Logs writes what the workload has written so far.
func (in *instance) Logs(ctx context.Context, stdout, stderr io.Writer) error {
	in.mu.Lock()
	closed := in.closed
	in.mu.Unlock()
	if closed {
		return fmt.Errorf("%w: the instance is closed", ErrState)
	}
	return in.p.logs(ctx, in.box.workloadID, stdout, stderr, in.p.logLimit)
}

// Close implements [isolation.Instance]. It removes the objects first, and
// waits neither for code of the caller nor, beyond the call timeout, for
// anything else. It also works with a context that has ended. A Close that
// fails can be called again; until one succeeds, a broken workload is still
// being stopped.
func (in *instance) Close(ctx context.Context) error {
	in.op.Lock()
	defer in.op.Unlock()
	return in.discard(ctx)
}

// discard stops and removes everything. The caller holds op.
func (in *instance) discard(ctx context.Context) error {
	in.mu.Lock()
	closed := in.closed
	// The removal looks like a break to the watch.
	in.closing = !closed
	in.mu.Unlock()
	if closed {
		return nil
	}
	if err := in.p.remove(ctx, in.box.set); err != nil {
		in.mu.Lock()
		defer in.mu.Unlock()
		in.closing = false
		return err
	}
	in.mu.Lock()
	in.closing, in.closed = false, true
	// Killed by the removal, or never started.
	if in.started {
		in.finishLocked(137, in.reason)
	} else {
		in.finishLocked(0, fmt.Errorf("%w: closed before the start", ErrState))
	}
	in.mu.Unlock()
	in.end()
	in.endStop()
	in.drain()
	in.p.release(in.key)
	return nil
}

// waivers are the guarantees that the report says are waived.
func waivers(r isolation.Report) map[isolation.Guarantee]string {
	m := map[isolation.Guarantee]string{}
	for _, w := range r.Waivers {
		m[w.Guarantee] = w.Reason
	}
	return m
}
