package workload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// Workload is a running container, as [Runner.Start] returns it. It is safe for
// concurrent use. It is an isolation.LogFollower whatever the platform
// is: see [Workload.FollowLogs].
//
// The methods of the embedded isolation.Instance that it does not replace are
// the platform's: Wait blocks until the container has stopped and returns its
// exit code, Logs writes its output until Close, Broken is closed when the
// isolation is lost, Report says what was checked, and Start returns an error,
// as the workload was started. Call Close on the Workload, never on the
// Instance: only the former revokes the grant.
//
// A workload without a network ([NoNetwork]) has no grant: Revoke does nothing
// and returns nil, and Close only removes.
//
// When the container exits or its isolation breaks, the grant is revoked
// without a call. A failed attempt is repeated, after 1 second and then twice
// as long each time up to 1 minute, until one succeeds or Close is called;
// RevokeError tells that it has not yet.
//
// There is no Stop that keeps the container: isolation.Instance can only stop
// a workload by removing it. Use Revoke to end its access and read its output,
// then Close.
type Workload struct {
	isolation.Instance
	s *state
}

type state struct {
	r     *Runner
	key   key
	lease *lease

	watching context.CancelFunc
	watcher  sync.WaitGroup

	closing sync.Mutex // one removal at a time
}

// watch returns the Workload of a started instance, and revokes its grant when
// it exits or its isolation breaks.
func (r *Runner) watch(in isolation.Instance, k key, l *lease) *Workload {
	ctx, cancel := context.WithCancel(context.Background())
	s := &state{r: r, key: k, lease: l, watching: cancel}
	// How what failed is repeated.
	retry := backoff.Policy{Base: time.Second, Max: time.Minute, Jitter: 0.2}
	s.watcher.Go(func() {
		exited := make(chan struct{})
		s.watcher.Go(func() {
			// Any other error than ErrBroken says nothing about the
			// workload: ask again.
			if backoff.Retry(ctx, retry, func(ctx context.Context) error {
				if _, err := in.Wait(ctx); err != nil && !errors.Is(err, isolation.ErrBroken) {
					return fmt.Errorf("workload: wait: %w", err)
				}
				return nil
			}, backoff.WithMaxAttempts(0)) == nil {
				close(exited)
			}
		})
		select {
		case <-in.Broken():
		case <-exited:
		case <-ctx.Done():
			return
		}
		// Until the grant is revoked, or Close takes over. Each failed
		// attempt is logged.
		_ = backoff.Retry(ctx, retry, func(ctx context.Context) error {
			return l.await(ctx, ctx.Done(), nil)
		}, backoff.WithMaxAttempts(0))
	})
	return &Workload{Instance: in, s: s}
}

// ID returns the ID of the workload, also when it was generated.
func (w *Workload) ID() string { return w.s.key.id }

// Generation returns the number that tells this start of the ID from others.
func (w *Workload) Generation() int64 { return w.s.key.generation }

// Format implements [fmt.Formatter]. It shows only the ID and the generation.
func (w Workload) Format(f fmt.State, _ rune) {
	if w.s == nil {
		_, _ = fmt.Fprint(f, "workload.Workload{}")
		return
	}
	_, _ = fmt.Fprintf(f, "workload.Workload{ID:%q Generation:%d}", w.s.key.id, w.s.key.generation)
}

// FollowLogs is isolation.LogFollower: it writes the output so far and then
// what comes, until the workload has ended and all of it is written (nil), ctx
// ends, or the output can no longer be read. nil says only that the output is
// complete; how the workload ended is for Wait to say. A platform that keeps
// both streams in one log writes all of it to stdout, and output that the
// platform has rotated away is not seen.
//
// Call it before [Workload.Close]: after Close it may fail, and a Close while
// it runs may end it with an error, the output cut short.
//
// It returns [ErrUnsupported] when the instance of the platform cannot follow,
// also when a type that wraps it hides that, and the error of the platform.
func (w *Workload) FollowLogs(ctx context.Context, stdout, stderr io.Writer) error {
	f, ok := w.Instance.(isolation.LogFollower)
	if !ok {
		return fmt.Errorf("%w: the platform cannot follow the output", ErrUnsupported)
	}
	if err := f.FollowLogs(ctx, stdout, stderr); err != nil {
		return scrub(fmt.Errorf("workload: follow logs: %w", err), w.s.lease.secrets()...)
	}
	return nil
}

// Revoke ends the grant of the workload and leaves the container as it is: the
// gateway then refuses it, and its output can still be read. The token is not
// renewed any more, also when revoking failed. A renewal that is under way is
// canceled and waited for, and what it issued is revoked too. After Revoke
// returned nil, calling it again does nothing.
//
// Calls that overlap share one Grant.Revoke, and its failure; see Close for
// its exception. It goes on when ctx has ended, for at most the revoke timeout.
// It returns an error matching [ErrRevoke].
func (w *Workload) Revoke(ctx context.Context) error { return w.s.lease.end(ctx) }

// RevokeError tells, without waiting, why the grant of a workload that is to be
// revoked is not: the error of the latest attempt, matching [ErrRevoke]. It is
// nil before anything asked to revoke, while the first attempt runs, and after
// one succeeded. It is how an application learns, without a logger, that the
// automatic revocation of an ended workload keeps failing.
func (w *Workload) RevokeError() error { return w.s.lease.failure() }

// Close revokes the grant, and then stops the container and removes everything
// of the workload. A failed revocation does not stop the removal. When an
// attempt that was already under way fails, such as the one after an exit,
// Close makes one more in the time left. It replaces the Close of the Instance,
// and like it works also when ctx has ended. It waits at most for the revoke
// timeout before it starts removing.
//
// It returns nil only when the grant is revoked, also what a renewal issued
// that was under way, and everything is removed. Otherwise it returns an error
// matching [ErrRevoke], the error of the platform's removal, or both. Calling
// it again retries what failed; nothing else does.
func (w *Workload) Close(ctx context.Context) error {
	s := w.s
	s.watching()
	// Before the lock: calls that overlap share the attempt.
	revoked := s.lease.endForClose(ctx)
	s.watcher.Wait()
	s.closing.Lock()
	defer s.closing.Unlock()
	// From here Sweep may remove what the removal leaves.
	s.r.drop(s.key)
	var removed error
	if err := w.Instance.Close(ctx); err != nil {
		removed = scrub(fmt.Errorf("workload: remove: %w", err), s.lease.secrets()...)
	}
	return errors.Join(revoked, removed)
}
