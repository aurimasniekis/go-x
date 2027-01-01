package docker

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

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
	// the instance is closed. work does so in a goroutine of tasks.
	with  func(func(context.Context))
	work  func(func(context.Context))
	end   context.CancelFunc
	ended <-chan struct{}
	tasks sync.WaitGroup

	op       sync.Mutex // one Start or Close at a time
	starting sync.Mutex // held while the process is started or stopped

	mu      sync.Mutex // guards what follows
	started bool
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
	in := &instance{
		p: p, key: key, box: s, pf: pf, ports: ports, dns: true,
		end: end, ended: life.Done(), broken: make(chan struct{}), done: make(chan struct{}),
	}
	in.with = func(call func(context.Context)) { call(life) }
	in.work = func(task func(context.Context)) { in.tasks.Go(func() { task(life) }) }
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

// stopWork ends the goroutines of the instance and waits for them.
func (in *instance) stopWork() {
	in.end()
	in.tasks.Wait()
}

// Report implements [isolation.Instance].
func (in *instance) Report() isolation.Report {
	r := in.report
	r.Findings = slices.Clone(r.Findings)
	for i := range r.Findings {
		r.Findings[i].Evidence = slices.Clone(r.Findings[i].Evidence)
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
	v, err := in.p.readBack(ctx, in.box, unstarted)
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
	if err := in.p.startContainer(ctx, in.box.workloadID); err != nil {
		return err
	}
	in.mu.Lock()
	in.started = true
	in.mu.Unlock()
	holder, err := in.p.inspect(ctx, in.box.holderID)
	if err != nil {
		return err
	}
	if !slices.Equal(networks(holder), []string{in.box.network}) {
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

// breakWith closes Broken and stops the workload in the background.
func (in *instance) breakWith(why string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.closed || in.finished() || in.reason != nil || in.ending() {
		return
	}
	reason := fmt.Errorf("%w: %s", isolation.ErrBroken, clean(why))
	in.reason = reason
	close(in.broken)
	in.p.log.Warn("docker: isolation broken", "workload", in.key.id, "generation", in.key.generation, "reason", clean(why))
	in.work(func(ctx context.Context) { in.stopBroken(context.WithoutCancel(ctx), reason) })
}

// stopAttempts is how often stopping a broken workload is tried.
const stopAttempts = 3

// stopBroken kills the workload and reports whether it stopped. It goes on
// when the instance is closed in the meantime.
func (in *instance) stopBroken(ctx context.Context, reason error) {
	in.starting.Lock()
	defer in.starting.Unlock()
	code, err := 0, error(nil)
	for attempt := range stopAttempts {
		if attempt > 0 {
			<-in.p.clock.After(time.Second)
		}
		// The inspection says whether it worked.
		_ = in.p.api.mutate(ctx, http.MethodPost, "/containers/"+in.box.workloadID+"/kill", nil, nil, nil)
		var c containerInspect
		c, err = in.p.inspect(ctx, in.box.workloadID)
		if isStatus(err, http.StatusNotFound) {
			err = nil
			break
		}
		if err == nil && c.State.Running {
			err = &EngineError{Op: "kill", Message: "the workload still runs"}
		}
		if err == nil {
			code = c.State.ExitCode
			break
		}
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if err != nil {
		in.finishLocked(-1, fmt.Errorf("%w: %w: %w", reason, isolation.ErrStopUnconfirmed, err))
		return
	}
	in.finishLocked(code, reason)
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

// Close implements [isolation.Instance].
func (in *instance) Close(ctx context.Context) error {
	in.op.Lock()
	defer in.op.Unlock()
	return in.discard(ctx)
}

// discard stops and removes everything. The caller holds op.
func (in *instance) discard(ctx context.Context) error {
	in.mu.Lock()
	closed := in.closed
	in.mu.Unlock()
	if closed {
		return nil
	}
	in.stopWork()
	if err := in.p.remove(ctx, in.box.set); err != nil {
		return err
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.closed = true
	// Killed by the removal, or never started.
	if in.started {
		in.finishLocked(137, in.reason)
	} else {
		in.finishLocked(0, fmt.Errorf("%w: closed before the start", ErrState))
	}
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
