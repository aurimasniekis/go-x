package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

// killGrace is the grace period, in seconds, of the Pod of a workload that may
// not run on: the shortest one with which the kubelet still confirms that the
// container stopped.
const killGrace = 1

// stopAttempts is how often stopping a broken workload is tried before
// [isolation.Instance] Wait says that it is not confirmed. The attempts go on
// after that.
const stopAttempts = 3

// readLimit bounds the read that comes before a deletion of the workload's Pod,
// so that a read that hangs does not hold the deletion back.
const readLimit = 5 * time.Second

// logsAtOnce bounds the warnings that wait for the caller's log handler.
const logsAtOnce = 8

// The waits between the attempts. The one for the Pod stays short: it is what
// still runs.
func killPolicy() backoff.Policy {
	return backoff.Policy{Base: 200 * time.Millisecond, Max: 5 * time.Second}
}

func detachPolicy() backoff.Policy {
	return backoff.Policy{Base: 200 * time.Millisecond, Max: 30 * time.Second}
}

// breakWith closes Broken, and kills the workload and detaches the gateway,
// each on its own and again and again until it is done or the instance is
// closed: neither waits for the other, nor for whoever found the break.
func (in *instance) breakWith(why string) {
	reason := fmt.Errorf("%w: %s", isolation.ErrBroken, kube.Clean(why))
	in.mu.Lock()
	if in.closed || in.reason != nil {
		in.mu.Unlock()
		return
	}
	in.reason = reason
	close(in.broken)
	in.stops.Go(func() { in.kill(reason) })
	in.stops.Go(in.detachUntilDone)
	in.mu.Unlock()
	in.warn("kubernetes: isolation broken", "generation", in.gen.generation, "reason", kube.Clean(why))
}

// warn logs a warning without waiting for the handler of the caller, which may
// block: nothing that stops or watches a workload waits for it. Warnings are
// dropped while too many wait.
func (in *instance) warn(message string, args ...any) {
	select {
	case in.logs <- struct{}{}:
	default:
		return
	}
	args = append([]any{"workload", in.gen.id}, args...)
	go func() {
		defer func() { <-in.logs }()
		in.p.log.Warn(message, args...)
	}()
}

// kill deletes the Pod of a broken workload until its container is shown to
// have stopped, or nothing is left to delete.
func (in *instance) kill(reason error) {
	p := in.p
	for attempt := 1; ; attempt++ {
		code, final, err := in.stopPod(in.stopping)
		if in.stopping.Err() != nil {
			return // Close has taken over.
		}
		in.mu.Lock()
		switch {
		case err == nil:
			in.finishLocked(code, reason)
		case final || attempt >= stopAttempts:
			in.finishLocked(-1, fmt.Errorf("%w: %w: %w", reason, isolation.ErrStopUnconfirmed, err))
		}
		in.mu.Unlock()
		if err == nil || final {
			return
		}
		in.warn("kubernetes: the broken workload is not stopped yet", "attempt", attempt, "error", err)
		select {
		case <-in.stopping.Done():
			return
		case <-p.clock.After(killPolicy().Delay(attempt, nil)):
		}
	}
}

// detachUntilDone closes the connections of a broken workload.
func (in *instance) detachUntilDone() {
	for attempt := 1; ; attempt++ {
		err := in.detach(in.stopping)
		if err == nil || in.stopping.Err() != nil {
			return
		}
		in.warn("kubernetes: detach failed", "attempt", attempt, "error", err)
		select {
		case <-in.stopping.Done():
			return
		case <-in.p.clock.After(detachPolicy().Delay(attempt, nil)):
		}
	}
}

var errUnconfirmed = errors.New("kubernetes: nothing shows that the container stopped")

// asked notes that the platform's own request is what deletes the Pod, so that
// its absence shows that the kubelet stopped it.
func (in *instance) asked() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.deleting = true
}

func (in *instance) hasAsked() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.deleting
}

// stoppedBy reports whether the Pod as read shows that the workload does not
// run, with its exit code, and remembers it. The phase of the Pod alone shows
// that only before the gate was let go: Kubernetes writes "Failed" also for a
// Pod of a node that is gone, without a kubelet that stopped anything. With the
// condition "TerminationByKubelet" it is the kubelet's own statement, which it
// sends only once no container of the Pod can still run.
func (in *instance) stoppedBy(got *pod) (int, bool) {
	s := statusOf(got.Status.ContainerStatuses, containerWorkload).State
	in.mu.Lock()
	defer in.mu.Unlock()
	switch {
	case s.Terminated != nil:
		in.sawEnd = true
		return s.Terminated.ExitCode, true
	case s.Running == nil && got.Status.Phase == "Failed" && got.Status.evictedByKubelet():
		in.sawEnd = true
		return killedCode, true
	case !in.released && s.Running == nil && (got.Status.Phase == "Failed" || got.Status.Phase == "Succeeded"):
		return killedCode, true
	}
	return killedCode, false
}

func (in *instance) readPod(ctx context.Context) (pod, error) {
	ctx, cancel := context.WithTimeout(ctx, min(readLimit, in.p.callTimeout))
	defer cancel()
	var got pod
	err := in.p.api.Get(ctx, in.p.path(in.p.namespaces.Workload, "pods/"+in.gen.name), &got)
	return got, err
}

// live reports the phases of a Pod that the API server does not remove without
// its kubelet.
func live(phase string) bool { return phase == "Pending" || phase == "Running" }

// deletePod deletes the workload's Pod, which before and unread are the last
// read of, and reports whether it was there. The request counts as the
// platform's own only if the read showed that nobody had asked before, since a
// deletion of someone else may be one that no kubelet answers, and if the Pod
// had not ended: the API server removes a Pod in phase "Failed" or
// "Succeeded" at once, without asking a kubelet. The phase is taken from the
// read and from the answer to the deletion, as it may change in between.
func (in *instance) deletePod(ctx context.Context, grace int, before *pod, unread error) (bool, error) {
	var deleted pod
	found, err := in.p.api.DeleteFound(ctx, in.p.path(in.p.namespaces.Workload, "pods/"+in.gen.name), in.podUID, grace, &deleted)
	if found && err == nil && unread == nil && before.Metadata.DeletionTimestamp == "" &&
		live(before.Status.Phase) && live(deleted.Status.Phase) {
		in.asked()
	}
	return found, err
}

// removeWorkloadPod is the deletion of the workload's Pod by [instance.discard].
func (in *instance) removeWorkloadPod(ctx context.Context, grace int) error {
	got, unread := in.readPod(ctx)
	if unread == nil && got.Metadata.UID == in.podUID {
		in.stoppedBy(&got)
	}
	_, err := in.deletePod(ctx, grace, &got, unread)
	return err
}

// stopPod is one attempt to delete the Pod and to see that the workload
// stopped. It returns the exit code of the workload, or an error when nothing
// shows that it stopped: a Pod that someone else removed may still run on its
// node. final means that another attempt cannot do better.
func (in *instance) stopPod(ctx context.Context) (code int, final bool, err error) {
	p := in.p
	// gone is the end of it when the Pod does not exist.
	gone := func() (int, bool, error) {
		if in.hasAsked() {
			return killedCode, true, nil
		}
		return -1, true, errUnconfirmed
	}
	absent := func(got *pod, err error) bool {
		return kube.IsNotFound(err) || err == nil && got.Metadata.UID != in.podUID
	}
	got, unread := in.readPod(ctx)
	switch {
	case absent(&got, unread):
		return gone()
	case unread == nil:
		if code, ok := in.stoppedBy(&got); ok {
			// It does not run, whatever becomes of the Pod.
			_, _ = in.deletePod(ctx, 0, &got, unread)
			return code, true, nil
		}
	}
	// The Pod is deleted also when it cannot be read.
	found, err := in.deletePod(ctx, killGrace, &got, unread)
	switch {
	case kube.IsConflict(err):
		// Not every conflict says that the Pod is another one.
		if now, rerr := in.readPod(ctx); absent(&now, rerr) {
			return gone()
		}
		return -1, false, errors.Join(errUnconfirmed, err)
	case err != nil:
		return -1, false, errors.Join(errUnconfirmed, err)
	case !found:
		return gone()
	}
	ctx, cancel := context.WithTimeout(ctx, p.callTimeout+killGrace*time.Second)
	defer cancel()
	for {
		now, err := in.readPod(ctx)
		switch {
		case absent(&now, err):
			return gone()
		case err == nil:
			if code, ok := in.stoppedBy(&now); ok {
				return code, true, nil
			}
		}
		select {
		case <-p.clock.After(p.poll):
		case <-ctx.Done():
			return -1, false, errors.Join(errUnconfirmed, ctx.Err())
		}
	}
}
