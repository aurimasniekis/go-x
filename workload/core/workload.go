package workload

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// Workload is a running container, as [Runner.Start] returns it. It is safe for
// concurrent use.
//
// The methods of the embedded isolation.Instance that it does not replace are
// the platform's: Wait blocks until the container has stopped and returns its
// exit code, Logs writes its output until Close, Broken is closed when the
// isolation is lost, Report says what was checked, and Start returns an error,
// as the workload was started. Call Close on the Workload, never on the
// Instance: only the former revokes the grant.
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

	closing sync.Mutex // one Close at a time
}

// watch returns the Workload of a started instance, and revokes its grant when
// it exits or its isolation breaks.
func (r *Runner) watch(in isolation.Instance, k key, l *lease) *Workload {
	ctx, cancel := context.WithCancel(context.Background())
	s := &state{r: r, key: k, lease: l, watching: cancel}
	s.watcher.Go(func() {
		exited := make(chan struct{})
		s.watcher.Go(func() {
			_, err := in.Wait(ctx)
			// Any other error says nothing about the workload.
			if ctx.Err() == nil && (err == nil || errors.Is(err, isolation.ErrBroken)) {
				close(exited)
			}
		})
		select {
		case <-in.Broken():
		case <-exited:
		case <-ctx.Done():
			return
		}
		if err := l.end(ctx); err != nil {
			l.log.Error("workload: the grant of an ended workload was not revoked", "error", err)
		}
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

// Revoke ends the grant of the workload and leaves the container as it is: the
// gateway then refuses it, and its output can still be read. The token is not
// renewed any more, also when revoking failed. After it succeeded, calling it
// again does nothing.
//
// It goes on when ctx has ended, for at most the revoke timeout. It returns an
// error matching [ErrRevoke].
func (w *Workload) Revoke(ctx context.Context) error { return w.s.lease.end(ctx) }

// Close revokes the grant, and then stops the container and removes everything
// of the workload. A failed revocation does not stop the removal. It replaces
// the Close of the Instance, and like it works also when ctx has ended.
//
// It returns an error matching [ErrRevoke], the error of the platform's
// removal, or both. Calling it again retries what failed; after both succeeded
// it returns nil.
func (w *Workload) Close(ctx context.Context) error {
	s := w.s
	s.closing.Lock()
	defer s.closing.Unlock()
	revoked := s.lease.end(ctx)
	s.watching()
	s.watcher.Wait()
	// From here Sweep may remove what the removal leaves.
	s.r.drop(s.key)
	var removed error
	if err := w.Instance.Close(ctx); err != nil {
		removed = scrub(fmt.Errorf("workload: remove: %w", err), s.lease.secrets()...)
	}
	return errors.Join(revoked, removed)
}
