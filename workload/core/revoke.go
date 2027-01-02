package workload

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// lease is the grant of one workload as the Runner holds it: how to end it,
// and the token that the platform asks for.
type lease struct {
	revoke  func(context.Context) error
	renew   func(context.Context) (string, time.Time, error)
	timeout time.Duration
	now     func() time.Time
	log     *slog.Logger

	ending atomic.Bool // no token is handed out any more

	revoking sync.Mutex // one revocation at a time
	revoked  bool

	mu      sync.Mutex // guards what follows
	token   string
	seen    []string // the latest tokens, to cut out of errors
	expires time.Time
	asked   bool
}

// maxSeen bounds the tokens that are remembered.
const maxSeen = 8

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

// end revokes the grant, unless an earlier call has done so. It goes on when
// ctx has ended, for at most the revoke timeout.
func (l *lease) end(ctx context.Context) error {
	l.ending.Store(true)
	l.revoking.Lock()
	defer l.revoking.Unlock()
	if l.revoked || l.revoke == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), l.timeout)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- func() (err error) {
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
		}()
	}()
	var err error
	select {
	case err = <-result:
	case <-ctx.Done():
		err = fmt.Errorf("%w: Grant.Revoke did not return: %w", ErrRevoke, ctx.Err())
	}
	l.revoked = err == nil
	return scrub(err, l.secrets()...)
}

// gatewayToken is the GatewayToken of the launch. The first call returns the
// token of the grant, every later one renews it.
func (l *lease) gatewayToken(ctx context.Context) (string, time.Time, error) {
	if l.ending.Load() {
		return "", time.Time{}, errEnded
	}
	l.mu.Lock()
	token, expires, first := l.token, l.expires, !l.asked
	l.asked = true
	l.mu.Unlock()
	expired := !expires.IsZero() && !expires.After(l.now())
	if l.renew == nil || first && !expired {
		return token, expires, nil
	}
	next, until, err := l.renew(ctx)
	l.mu.Lock()
	l.sawLocked(next)
	l.mu.Unlock()
	if err != nil {
		err = scrub(fmt.Errorf("workload: renew the grant: %w", err), l.secrets()...)
		l.log.Warn("workload: the grant was not renewed", "error", err)
		return "", time.Time{}, err
	}
	if l.ending.Load() {
		return "", time.Time{}, errEnded
	}
	l.mu.Lock()
	l.sawLocked(l.token)
	l.token, l.expires = next, until
	l.mu.Unlock()
	return next, until, nil
}
