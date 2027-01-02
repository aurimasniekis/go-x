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
	// After the stop is under way: a handler of the caller may take its time.
	in.p.log.Warn("kubernetes: isolation broken", "workload", in.gen.id, "generation", in.gen.generation, "reason", kube.Clean(why))
}

// kill deletes the Pod of a broken workload until its container is shown to
// have stopped, or nothing is left to delete.
func (in *instance) kill(reason error) {
	p := in.p
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(in.stopping, p.callTimeout+killGrace*time.Second)
		code, final, err := in.stopPod(ctx)
		cancel()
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
		p.log.Warn("kubernetes: the broken workload is not stopped yet", "workload", in.gen.id, "attempt", attempt, "error", err)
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
		in.p.log.Warn("kubernetes: detach failed", "workload", in.gen.id, "attempt", attempt, "error", err)
		select {
		case <-in.stopping.Done():
			return
		case <-in.p.clock.After(detachPolicy().Delay(attempt, nil)):
		}
	}
}

var errUnconfirmed = errors.New("kubernetes: nothing shows that the container stopped")

// asked notes that the platform asked for the Pod to be deleted, so that its
// absence shows that the kubelet stopped it.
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

// stopPod is one attempt to delete the Pod and to see that the workload
// stopped. It returns the exit code of the workload, or an error when nothing
// shows that it stopped: a Pod that someone else removed may still run on its
// node. final means that another attempt cannot do better.
func (in *instance) stopPod(ctx context.Context) (code int, final bool, err error) {
	p := in.p
	path := p.path(p.namespaces.Workload, "pods/"+in.gen.name)
	ended := func(got *pod) (int, bool) {
		if t := statusOf(got.Status.ContainerStatuses, containerWorkload).State.Terminated; t != nil {
			return t.ExitCode, true
		}
		return killedCode, got.Status.Phase == "Failed" || got.Status.Phase == "Succeeded"
	}
	// gone is the end of it when the Pod does not exist.
	gone := func() (int, bool, error) {
		if in.hasAsked() {
			return killedCode, true, nil
		}
		return -1, true, errUnconfirmed
	}
	var got pod
	unread := p.api.Get(ctx, path, &got)
	switch {
	case kube.IsNotFound(unread), unread == nil && got.Metadata.UID != in.podUID:
		return gone()
	case unread == nil:
		if code, ok := ended(&got); ok {
			// It does not run, whatever becomes of the Pod.
			_ = p.api.Delete(ctx, path, in.podUID, 0)
			return code, true, nil
		}
	}
	// The Pod is deleted also when it cannot be read.
	found, err := p.api.DeleteFound(ctx, path, in.podUID, killGrace)
	if kube.IsConflict(err) {
		return gone()
	}
	if err != nil {
		return -1, false, errors.Join(errUnconfirmed, err)
	}
	if !found {
		return gone()
	}
	// A deletion of someone else may have been one without a kubelet to
	// answer it.
	if unread != nil || got.Metadata.DeletionTimestamp == "" {
		in.asked()
	}
	for {
		var now pod
		err := p.api.Get(ctx, path, &now)
		switch {
		case kube.IsNotFound(err), err == nil && now.Metadata.UID != in.podUID:
			return gone()
		case err == nil:
			if code, ok := ended(&now); ok {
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
