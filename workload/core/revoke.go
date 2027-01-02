package workload

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// A lease is ended by revoking its grant, and a renewal of its token may
// overlap with that. The states of a lease:
//
//	held      nothing has asked to end it: tokens are handed out and renewed
//	revoking  it is ending and an attempt to revoke runs
//	unrevoked it is ending, no attempt runs, and there is something to revoke
//	draining  what was there is revoked, but a renewal is still under way
//	revoked   all is revoked and no renewal is under way
//
// The transitions:
//
//	held      -> revoking   end: Revoke, Close, exit, broken isolation, a failed start
//	revoking  -> revoked    the attempt succeeded
//	revoking  -> draining   it succeeded, but a renewal has yet to return
//	revoking  -> revoking   a renewal returns; when the attempt succeeds, the
//	                        next one follows at once, as it does not cover that
//	revoking  -> unrevoked  the attempt failed or did not return in time
//	unrevoked -> revoking   end again (the caller, or the retry of the automatic
//	                        revocation), or a renewal returns
//	draining  -> revoking   a renewal returns
//
// No renewal starts after held, so revoked is final. There is one attempt at a
// time, and every caller that waits shares it. One exception: Close, when the
// attempt it joined was under way before and fails, makes one more of its own in
// the time left of its wait.
//
// Ending also cancels the context of the renewals under way.
//
// In the fields: "ending" is every state but held. "need" counts what has to be
// revoked, 1 for the grant and 1 for each renewal that returned since, as that
// may have issued a token; "covered" is the need when the latest successful
// attempt began.
type lease struct {
	revoke  func(context.Context) error
	renew   func(context.Context) (string, time.Time, error)
	timeout time.Duration
	now     func() time.Time
	log     *slog.Logger

	mu       sync.Mutex // guards what follows
	token    string
	seen     []string // the latest tokens, to cut out of errors
	expires  time.Time
	asked    bool
	ending   bool
	renewing int // renewals under way
	need     uint64
	covered  uint64
	current  *attempt      // the attempt under way, nil for none
	idle     chan struct{} // set when ending, closed when no renewal is under way
	halted   chan struct{} // set by the first renewal, closed when ending
	failed   error         // why it is not revoked, as last seen
}

// attempt is one call of Grant.Revoke.
type attempt struct {
	covers   uint64
	deadline time.Time
	done     chan struct{}
	err      error // read it after done
}

// maxSeen bounds the tokens that are remembered.
const maxSeen = 8

// errAbandoned is what await returns when it was told to stop waiting.
var errAbandoned = errors.New("workload: not waiting for the revocation")

func (l *lease) secrets() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{l.token}, l.seen...)
}

// sawLocked remembers a token. The caller holds mu.
func (l *lease) sawLocked(token string) {
	if token == "" || slices.Contains(l.seen, token) {
		return
	}
	if len(l.seen) == maxSeen {
		l.seen = l.seen[1:]
	}
	l.seen = append(l.seen, token)
}

// revokedLocked reports the state revoked.
func (l *lease) revokedLocked() bool {
	return l.ending && l.covered == l.need && l.renewing == 0
}

// failure is why the grant is not revoked, as last seen; nil when it is, when
// nothing asked to revoke it, or while the first attempt runs.
func (l *lease) failure() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failed
}

// end revokes the grant, unless that was done. It goes on when ctx has ended,
// for at most the revoke timeout.
func (l *lease) end(ctx context.Context) error { return l.await(ctx, nil, nil) }

// endForClose is end for [Workload.Close]. An attempt that was under way before
// and fails does not speak for it: nothing tries again after Close.
func (l *lease) endForClose(ctx context.Context) error {
	l.mu.Lock()
	earlier := l.current
	l.mu.Unlock()
	return l.await(ctx, nil, earlier)
}

// await ends the lease and waits, at most for the revoke timeout or until
// abandon is closed, for the state revoked or the failure of an attempt. The
// failure of the attempt earlier is not the end while there is time left.
func (l *lease) await(ctx context.Context, abandon <-chan struct{}, earlier *attempt) error {
	base := context.WithoutCancel(ctx)
	a, changed := l.advance(base)
	if changed == nil {
		return nil
	}
	// Made after the first attempt: it does not end before that one.
	wait, cancel := context.WithTimeout(base, l.timeout)
	defer cancel()
	until, _ := wait.Deadline()
	for {
		select {
		case <-changed:
		case <-abandon:
			return errAbandoned
		case <-wait.Done():
			// An attempt that ends no later than this wait has its own say.
			if a == nil || a.deadline.After(until) {
				return l.gaveUp(a == nil, wait.Err())
			}
			<-a.done
		}
		if a != nil && a.err != nil && (a != earlier || time.Until(until) <= 0) {
			return a.err
		}
		if a, changed = l.advance(base); changed == nil {
			return nil
		}
	}
}

// advance takes the lease on toward revoked. It returns what to wait for: the
// attempt under way and its done channel, or no attempt and the channel of the
// renewals. A nil channel says that there is nothing left to do.
func (l *lease) advance(ctx context.Context) (*attempt, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.ending {
		l.ending, l.need, l.idle = true, 1, make(chan struct{})
		if l.halted != nil {
			close(l.halted)
		}
		if l.renewing == 0 {
			close(l.idle)
		}
	}
	switch {
	case l.revoke == nil || l.revokedLocked():
		return nil, nil
	case l.covered < l.need:
		a := l.startLocked(ctx)
		return a, a.done
	}
	return nil, l.idle
}

// gaveUp is the error of a wait that took too long.
func (l *lease) gaveUp(renewing bool, cause error) error {
	what := "Grant.Revoke did not return"
	if renewing {
		what = "a renewal of the token has not returned"
	}
	err := fmt.Errorf("%w: %s: %w", ErrRevoke, what, cause)
	l.mu.Lock()
	if !l.revokedLocked() {
		l.failed = err
	}
	l.mu.Unlock()
	if renewing {
		l.log.Error("workload: the grant was not revoked", "error", err)
	}
	return err
}

// startLocked returns the attempt under way, and starts one when there is
// none. The caller holds mu.
func (l *lease) startLocked(ctx context.Context) *attempt {
	if l.current == nil {
		bounded, cancel := context.WithTimeout(ctx, l.timeout)
		deadline, _ := bounded.Deadline()
		l.current = &attempt{covers: l.need, deadline: deadline, done: make(chan struct{})}
		go l.run(ctx, bounded, cancel, l.current)
	}
	return l.current
}

// run makes one attempt, which takes at most the revoke timeout: a
// Grant.Revoke that does not return by then is left to itself.
func (l *lease) run(base, ctx context.Context, cancel context.CancelFunc, a *attempt) {
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- l.call(ctx) }()
	var err error
	select {
	case err = <-result:
	case <-ctx.Done():
		err = fmt.Errorf("%w: Grant.Revoke did not return: %w", ErrRevoke, ctx.Err())
	}
	err = scrub(err, l.secrets()...)
	if err != nil {
		l.log.Error("workload: the grant was not revoked", "error", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	a.err, l.failed, l.current = err, err, nil
	if err == nil {
		l.covered = a.covers
		if l.covered < l.need {
			l.startLocked(base)
		}
	}
	close(a.done)
}

func (l *lease) call(ctx context.Context) (err error) {
	defer func() {
		// The value may quote the token.
		if recover() != nil {
			err = fmt.Errorf("%w: Grant.Revoke panicked", ErrRevoke)
		}
	}()
	if err := l.revoke(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrRevoke, err)
	}
	return nil
}

// gatewayToken is the GatewayToken of the launch. The first call returns the
// token of the grant, every later one renews it.
func (l *lease) gatewayToken(ctx context.Context) (string, time.Time, error) {
	now := l.now()
	l.mu.Lock()
	if l.ending {
		l.mu.Unlock()
		return "", time.Time{}, errEnded
	}
	token, expires, first := l.token, l.expires, !l.asked
	l.asked = true
	expired := !expires.IsZero() && !expires.After(now)
	if l.renew == nil || first && !expired {
		l.mu.Unlock()
		return token, expires, nil
	}
	l.renewing++
	if l.halted == nil {
		l.halted = make(chan struct{})
	}
	halted := l.halted
	l.mu.Unlock()
	// What ends the lease also ends the renewal.
	renewal, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-halted:
			cancel()
		case <-renewal.Done(): // it has returned
		}
	}()

	returned := false
	defer func() {
		if !returned { // it panicked
			l.renewed(ctx, "", time.Time{}, false)
		}
	}()
	next, until, err := l.renew(renewal)
	returned = true
	if l.renewed(ctx, next, until, err == nil) {
		return "", time.Time{}, errEnded
	}
	if err != nil {
		err = scrub(fmt.Errorf("workload: renew the grant: %w", err), l.secrets()...)
		l.log.Warn("workload: the grant was not renewed", "error", err)
		return "", time.Time{}, err
	}
	return next, until, nil
}

// renewed takes in what a renewal returned and reports whether the lease is
// ending. Then the token is not kept, and what the renewal may have issued is
// revoked.
func (l *lease) renewed(ctx context.Context, next string, until time.Time, ok bool) (ending bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.renewing--
	l.sawLocked(next)
	if l.ending {
		l.need++
		l.startLocked(context.WithoutCancel(ctx))
		if l.renewing == 0 {
			close(l.idle)
		}
		return true
	}
	if ok {
		l.sawLocked(l.token)
		l.token, l.expires = next, until
	}
	return false
}
