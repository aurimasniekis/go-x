package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

// killedCode is the exit code of a workload that was removed while it ran.
const killedCode = 137

// instance is a prepared workload.
type instance struct {
	p       *Platform
	gen     generation
	plan    *plan
	cluster cluster

	// Set while it is prepared, read only afterwards.
	anchors   map[string]Owner
	forwards  []Forward
	addresses []netip.Addr // of the Service
	sources   []netip.Addr // of the Pod
	hosts     []netip.Addr // of the Pod's node
	node      string
	told      bool // Attach was called
	rules     Rules
	want      pod
	// The last input of the start gate and when it was written, of the one
	// Prepare or Start that runs.
	input   gate.Input
	inputAt time.Time

	// The work of the instance, which ends when it is closed.
	work  func(func(context.Context))
	end   context.CancelFunc
	ended <-chan struct{}
	tasks sync.WaitGroup
	poke  chan struct{}

	op sync.Mutex // one Start or Close at a time

	// The stopping of a broken workload, which outlives the watch and ends
	// when the instance is closed.
	stopping context.Context //nolint:containedctx // of the goroutines of stops
	halt     context.CancelFunc
	stops    sync.WaitGroup
	logs     chan struct{} // warnings that wait for the log handler

	mu       sync.Mutex // guards what follows
	closing  bool       // Close removes the Pod
	deleting bool       // the platform's own request deletes the Pod
	sawEnd   bool       // the kubelet showed the workload's container terminated
	evicted  time.Time  // when the Pod was first seen evicted
	podUID   string
	found    findings
	started  bool // the gate was let go
	released bool // the release was written, so the workload may exist
	closed   bool
	reason   error // why the isolation broke
	broken   chan struct{}
	done     chan struct{} // closed when Wait can return
	code     int
	waitErr  error
}

func (p *Platform) newInstance(g generation, w *plan, c cluster) *instance {
	// The instance outlives the context of Prepare.
	life, end := context.WithCancel(context.Background())
	in := &instance{
		p: p, gen: g, plan: w, cluster: c, found: findings{}, end: end, ended: life.Done(),
		broken: make(chan struct{}), done: make(chan struct{}), poke: make(chan struct{}, 1),
		logs: make(chan struct{}, logsAtOnce),
	}
	in.work = func(task func(context.Context)) { in.tasks.Go(func() { task(life) }) }
	in.stopping, in.halt = context.WithCancel(context.Background())
	in.found.features(c.network.Features)
	return in
}

// Report is the result of the checks of this instance.
func (in *instance) Report() isolation.Report {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.found.report(in.cluster.platform(), in.p.supportOf(in.cluster), in.p.clock.Now(), in.plan.profile)
}

// Start checks the workload's network again and, if it passes, lets the start
// gate end, after which the kubelet creates the workload's container.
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
		// The Pod can be removed while it is being started, by whoever
		// found it ended first.
		if kube.IsNotFound(err) && !errors.Is(err, isolation.ErrRefused) {
			err = fmt.Errorf("%w: %w", in.refuse(isolation.VerifiedFirst, "the Pod or an object of it is gone"), err)
		}
		// The workload may exist, with more than it may have: it is killed.
		if derr := in.discard(ctx, killGrace); derr != nil {
			return fmt.Errorf("%w; cleanup: %w", err, derr)
		}
		return err
	}
	return nil
}

func (in *instance) refuse(g isolation.Guarantee, reason string) error {
	return violations{{Guarantee: g, Reason: reason, Remedy: "prepare the workload again"}}.refuse(in.cluster.platform())
}

// brokenBy returns the refusal for a workload that broke or ended, if it did.
func (in *instance) brokenBy() error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.reason != nil {
		return fmt.Errorf("%w: %w", in.refuse(isolation.FailsClosed, "the isolation broke"), in.reason)
	}
	select {
	case <-in.done:
		return fmt.Errorf("%w: %w", in.refuse(isolation.VerifiedFirst, "the Pod ended"), errors.Join(errPodEnded, in.waitErr))
	default:
		return nil
	}
}

func (in *instance) start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("kubernetes: start: %w", err)
	}
	if err := in.brokenBy(); err != nil {
		return err
	}
	c, err := in.p.read(ctx)
	if err != nil {
		return err
	}
	if c.platform() != in.cluster.platform() {
		return in.refuse(isolation.VerifiedFirst, "the cluster or its network plugin is not the one that was checked")
	}
	in.mu.Lock()
	in.found.features(c.network.Features)
	in.mu.Unlock()
	if err := in.refuseIfFailing(); err != nil {
		return err
	}
	if err := in.verify(ctx); err != nil {
		return err
	}
	if err := in.judge(); err != nil {
		return err
	}
	in.mu.Lock()
	in.released = true
	in.mu.Unlock()
	if err := in.runPhase(ctx, random()); err != nil {
		if broke := in.brokenBy(); broke != nil {
			return broke
		}
		return err
	}
	if err := in.awaitWorkload(ctx); err != nil {
		return err
	}
	// Read back again: what changed while it started.
	state, err := in.p.policies(ctx, in.rules)
	if err != nil {
		return in.unshown(err)
	}
	in.mu.Lock()
	state.record(in.found)
	in.mu.Unlock()
	if err := in.refuseIfFailing(); err != nil {
		return err
	}
	if err := in.judge(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("kubernetes: start: %w", err)
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.reason != nil {
		return fmt.Errorf("%w: %w", in.refuse(isolation.FailsClosed, "the isolation broke"), in.reason)
	}
	in.started = true
	in.signal()
	return nil
}

// awaitWorkload waits until the workload's container exists. While the gate
// still runs, its go is written again.
func (in *instance) awaitWorkload(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, in.p.gateTimeout)
	defer cancel()
	_, err := in.p.await(ctx, in.p.namespaces.Workload, in.gen.name, func(got *pod) bool {
		s := statusOf(got.Status.ContainerStatuses, containerWorkload).State
		if s.Running != nil || s.Terminated != nil {
			return true
		}
		if statusOf(got.Status.InitContainerStatuses, containerGate).State.Terminated == nil {
			in.tellAgain(ctx)
		}
		return false
	})
	return err
}

// signal asks the watcher to look now.
func (in *instance) signal() {
	select {
	case in.poke <- struct{}{}:
	default:
	}
}

// watchStart watches the instance from the moment it is prepared.
func (in *instance) watchStart() {
	retry := func(ctx context.Context) bool {
		select {
		case <-in.p.clock.After(time.Second):
			return true
		case <-ctx.Done():
			return false
		}
	}
	in.work(func(ctx context.Context) {
		q := url.Values{"fieldSelector": {"metadata.name=" + in.gen.name}}
		for ctx.Err() == nil {
			err := in.p.api.Watch(ctx, in.p.path(in.p.namespaces.Workload, "pods"), q, in.signal, retry)
			if ctx.Err() == nil {
				in.p.log.Debug("kubernetes: watch of the Pod ended", "error", err)
				retry(ctx)
			}
		}
	})
	in.work(func(ctx context.Context) {
		for ctx.Err() == nil {
			// A network that cannot watch, or that panics, leaves the checks
			// at intervals.
			err := in.p.networkWatch(ctx, in.rules, in.signal)
			if ctx.Err() == nil {
				in.p.log.Debug("kubernetes: watch of the network ended", "error", err)
				select {
				case <-in.p.clock.After(in.p.interval):
				case <-ctx.Done():
				}
			}
		}
	})
	in.work(in.watch)
}

func (p *Platform) networkWatch(ctx context.Context, r Rules, changed func()) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%w: watch panicked", ErrCaller)
		}
	}()
	return p.network.Watch(ctx, r, changed)
}

// watch checks the instance until it ends or breaks.
func (in *instance) watch(ctx context.Context) {
	good := in.p.clock.Now()
	for {
		// A check may hang, so it may not decide how long the workload runs
		// unchecked.
		left := in.deadline(good).Sub(in.p.clock.Now())
		result := make(chan verdict, 1)
		checkCtx, cancel := context.WithCancel(ctx)
		in.tasks.Go(func() { result <- in.check(checkCtx) })
		var v verdict
		select {
		case v = <-result:
		case <-in.p.clock.After(left):
			v = verdict{unknown: errCheckTimeout}
		case <-ctx.Done():
		}
		cancel()
		if ctx.Err() != nil {
			return
		}
		switch {
		case v.broken != "":
			in.breakWith(v.broken)
			return
		case v.ended:
			in.finishEnded(ctx, v)
			return
		case v.unknown == nil:
			good = in.p.clock.Now()
		case !in.p.clock.Now().Before(in.deadline(good)):
			why := "the isolation could not be checked for too long: "
			if !in.evictedAt(nil).IsZero() {
				why = evictedUnshown + ": "
			}
			in.breakWith(why + v.unknown.Error())
			return
		default:
			in.warn("kubernetes: check failed", "error", v.unknown)
		}
		// A third of what is left at most, so that the next check has the rest
		// to answer in: one that started when the time is up would break a
		// healthy workload.
		left = in.deadline(good).Sub(in.p.clock.Now())
		wait := max(min(in.p.interval, left/3), min(in.p.poll, left))
		select {
		case <-in.poke:
		case <-in.p.clock.After(wait):
		case <-ctx.Done():
			return
		}
	}
}

// verdict is what one check says. Without broken, ended or unknown the
// isolation is as it was.
type verdict struct {
	broken  string
	ended   bool
	code    int
	err     error // for Wait
	unknown error // nothing could be told
}

// transient reports an error that says nothing about the cluster: the server
// did not answer or asked to come back.
func transient(err error) bool {
	if answer, ok := errors.AsType[*APIError](err); ok {
		return answer.Status >= 500 || answer.Status == 429 || answer.Status == 408
	}
	var transport *url.Error
	var network net.Error
	return errors.As(err, &transport) || errors.As(err, &network) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

func failed(err error, what string) verdict {
	if transient(err) {
		return verdict{unknown: err}
	}
	return verdict{broken: what + ": " + err.Error()}
}

func (in *instance) check(ctx context.Context) verdict {
	p := in.p
	var got pod
	var raw json.RawMessage
	err := p.api.Get(ctx, p.path(p.namespaces.Workload, "pods/"+in.gen.name), &raw)
	if err == nil {
		err = json.Unmarshal(raw, &got)
	}
	in.mu.Lock()
	released, closing := in.released, in.closing
	in.mu.Unlock()
	// While Close removes the Pod, what becomes of it is expected, and what
	// may reach it is still checked: it may run for its grace period.
	if closing {
		switch {
		case kube.IsNotFound(err):
			return verdict{}
		case err != nil:
			return failed(err, "the Pod cannot be read")
		}
		return in.checkAround(ctx)
	}
	switch {
	case kube.IsNotFound(err):
		return verdict{broken: "the Pod was deleted"}
	case err != nil:
		return failed(err, "the Pod cannot be read")
	case got.Metadata.UID != in.podUID:
		return verdict{broken: "the Pod was replaced"}
	}
	s := statusOf(got.Status.ContainerStatuses, containerWorkload).State
	if since := in.evictedAt(&got); !since.IsZero() {
		return in.checkEvicted(ctx, &got, since)
	}
	switch {
	case got.Metadata.DeletionTimestamp != "":
		return verdict{broken: "the Pod is being deleted"}
	case !maps.Equal(got.Metadata.Labels, in.rules.podLabels()):
		return verdict{broken: "the labels of the Pod changed"}
	case samePod(raw, in.want, in.rules.AddedLabels) != nil:
		return verdict{broken: samePod(raw, in.want, in.rules.AddedLabels).Error()}
	case s.Terminated != nil && released:
		// The container can show its end before the Pod shows why.
		v := verdict{ended: true, code: s.Terminated.ExitCode}
		if got.Status.evictedByKubelet() {
			v.err = ErrEvicted
		}
		return v
	case released && s.Running == nil && got.Status.Phase == "Failed" && got.Status.evictedByKubelet():
		// Ended by its kubelet without the reason "Evicted": a preemption by
		// the kubelet or the shutdown of its node.
		return verdict{ended: true, code: killedCode, err: ErrEvicted}
	case got.Status.Phase == "Failed" || got.Status.Phase == "Succeeded":
		return verdict{broken: "the Pod ended without the workload: " + kube.Clean(got.Status.Reason)}
	case s.Running != nil && !released:
		return verdict{broken: "the workload runs although it was not started"}
	}
	return in.checkAround(ctx)
}

// evictedAt is when the Pod was first seen evicted, or zero. got may be nil.
func (in *instance) evictedAt(got *pod) time.Time {
	in.mu.Lock()
	defer in.mu.Unlock()
	if got != nil && in.evicted.IsZero() && got.Status.Reason == "Evicted" && got.Status.Phase == "Failed" {
		in.evicted = in.p.clock.Now()
	}
	return in.evicted
}

// checkEvicted waits for evidence that the workload of an evicted Pod stopped,
// which may come after the eviction shows. Deleting the Pod would show nothing,
// as the API server removes an ended Pod at once. Without evidence by the end
// of "lost after" the workload counts as broken.
func (in *instance) checkEvicted(ctx context.Context, got *pod, since time.Time) verdict {
	if code, ok := in.stoppedBy(got); ok {
		return verdict{ended: true, code: code, err: ErrEvicted}
	}
	if in.p.clock.Now().Sub(since) >= in.p.lostAfter {
		return verdict{broken: evictedUnshown}
	}
	return in.checkAround(ctx)
}

const evictedUnshown = "the Pod was evicted and nothing shows that the workload stopped"

// deadline is when a workload counts as broken without an answer: "lost after"
// after the last good check or, for an evicted Pod, after the eviction was
// first seen, which checks that fail do not put off.
func (in *instance) deadline(good time.Time) time.Time {
	if since := in.evictedAt(nil); !since.IsZero() && since.Before(good) {
		good = since
	}
	return good.Add(in.p.lostAfter)
}

// checkAround reads what says which network the Pod has.
func (in *instance) checkAround(ctx context.Context) verdict {
	p := in.p
	c, err := p.read(ctx)
	if err != nil {
		return failed(err, "the cluster cannot be read")
	}
	for namespace, owner := range in.anchors {
		var anchor object
		err := p.api.Get(ctx, p.path(namespace, "configmaps/"+owner.Name), &anchor)
		switch {
		case kube.IsNotFound(err) || err == nil && anchor.Metadata.UID != owner.UID:
			return verdict{broken: "an anchor of the workload was deleted"}
		case err != nil:
			return failed(err, "an anchor cannot be read")
		}
	}
	state, err := p.policies(ctx, in.rules)
	if err != nil {
		return failed(err, "the policies cannot be shown")
	}
	now := findings{}
	now.features(c.network.Features)
	state.record(now)
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, g := range isolation.Guarantees() {
		if _, waived := in.plan.profile.Waive[g]; waived {
			continue
		}
		if e := now[g]; e != nil && e.missing {
			state.record(in.found)
			in.found.features(c.network.Features)
			return verdict{broken: string(g) + " no longer holds: " + detail(e.details)}
		}
	}
	return verdict{}
}

// detach tells the gateway to close the connections of the generation.
func (in *instance) detach(ctx context.Context) error {
	return in.p.caller(ctx, "detach", func(ctx context.Context) error {
		return in.p.gateway.Controller.Detach(ctx, in.attachment(in.sources))
	})
}

// finishEnded closes the connections of a workload that ended by itself. Its
// objects stay until Close.
func (in *instance) finishEnded(ctx context.Context, v verdict) {
	if err := in.detach(ctx); err != nil && ctx.Err() == nil {
		in.warn("kubernetes: detach failed", "error", err)
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.finishLocked(v.code, v.err)
}

func (in *instance) finishLocked(code int, err error) {
	select {
	case <-in.done:
	default:
		in.code, in.waitErr = code, err
		close(in.done)
	}
}

// Wait blocks until the workload has stopped.
func (in *instance) Wait(ctx context.Context) (int, error) {
	select {
	case <-in.done:
	case <-ctx.Done():
		return 0, fmt.Errorf("kubernetes: wait: %w", ctx.Err())
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.code, in.waitErr
}

// Broken is closed when the isolation is lost or can no longer be confirmed.
func (in *instance) Broken() <-chan struct{} { return in.broken }

// Logs writes the output of the workload's container to stdout. Kubernetes
// keeps both streams in one, so stderr gets nothing.
func (in *instance) Logs(ctx context.Context, stdout, _ io.Writer) error {
	in.mu.Lock()
	closed, released := in.closed, in.released
	in.mu.Unlock()
	if closed {
		return fmt.Errorf("%w: the instance is closed", ErrState)
	}
	if !released {
		return nil
	}
	q := url.Values{"container": {containerWorkload}, "limitBytes": {strconv.FormatInt(in.p.logLimit, 10)}}
	return in.p.api.Raw(ctx, in.p.path(in.p.namespaces.Workload, "pods/"+in.gen.name)+"/log", q, stdout, in.p.logLimit)
}

// Close stops the workload and removes everything of the instance. A workload
// that runs is given the stop timeout; one that broke is killed at once, also
// when its isolation breaks while it is being closed.
func (in *instance) Close(ctx context.Context) error {
	in.op.Lock()
	defer in.op.Unlock()
	return in.discard(ctx, max(killGrace, int(in.p.stopTimeout.Seconds())))
}

// cleanupContext gives removal a time of its own, whatever became of ctx.
func (p *Platform) cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 2*p.callTimeout+p.stopTimeout)
}

// stopWatching ends the work that looks at the instance.
func (in *instance) stopWatching() {
	in.end()
	in.tasks.Wait()
}

// discard stops and removes everything, giving the workload grace seconds
// unless it broke. The caller holds op, or nothing else knows the instance
// yet. The instance is watched until its Pod is gone.
func (in *instance) discard(ctx context.Context, grace int) error {
	in.mu.Lock()
	closed := in.closed
	in.closing = !closed
	if in.reason != nil {
		grace = killGrace
	}
	in.mu.Unlock()
	if closed {
		return nil
	}
	in.signal()

	ctx, cancel := in.p.cleanupContext(ctx)
	defer cancel()
	err := in.p.remove(ctx, in.gen, &removal{
		attachment: in.attachment(in.sources), told: in.told, grace: grace,
		deletePod: in.removeWorkloadPod, sawPod: in.stoppedBy, stopped: in.stopWatching,
	})
	in.stopWatching()
	if err != nil {
		// Nothing watches a workload that could not be removed, so one that
		// may still run counts as broken.
		in.mu.Lock()
		// The gate can have been let go also when Start failed.
		running := in.started || in.released
		select {
		case <-in.done:
			running = false
		default:
		}
		in.closing = false
		in.mu.Unlock()
		if running {
			in.breakWith("the workload could not be removed: " + err.Error())
		}
		return err
	}
	in.mu.Lock()
	in.closed = true
	in.mu.Unlock()
	in.halt()
	in.stops.Wait()
	in.finishRemoved()
	in.p.release(in.gen.name)
	return nil
}

// finishRemoved ends Wait for an instance whose objects are gone. A workload
// that may have run counts as stopped only with evidence: the platform's own
// request deleted the Pod, or the kubelet showed the container terminated.
func (in *instance) finishRemoved() {
	in.mu.Lock()
	defer in.mu.Unlock()
	select {
	case <-in.done:
		return
	default:
	}
	// Removed while it ran, or never started.
	code, err := killedCode, in.reason
	if !in.started {
		code, err = 0, errors.Join(fmt.Errorf("%w: closed before the start", ErrState), in.reason)
	}
	if in.released && !in.deleting && !in.sawEnd {
		if in.reason == nil {
			in.reason = fmt.Errorf("%w: the Pod was gone, or being deleted by someone else, before it was closed", isolation.ErrBroken)
			close(in.broken)
			in.warn("kubernetes: nothing shows that the removed workload stopped", "generation", in.gen.generation)
		}
		code, err = -1, fmt.Errorf("%w: %w: %w", in.reason, isolation.ErrStopUnconfirmed, errUnconfirmed)
	}
	in.finishLocked(code, err)
}

var _ isolation.Instance = (*instance)(nil)
