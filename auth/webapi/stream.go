package webapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
)

// ErrSessionEnded is the [context.Cause] of a request context that
// [API.EndWithSession] canceled, and what a [CallerCheck] returns when the
// session or API token has ended.
var ErrSessionEnded = errors.New("webapi: session ended")

const (
	defaultRecheck = 30 * time.Second
	// recheckTimeout bounds one check, so that a store that hangs ends the
	// stream like one that fails.
	recheckTimeout = 10 * time.Second
)

// StreamOption configures [API.EndWithSession].
type StreamOption func(*streamSettings)

type streamSettings struct {
	recheck time.Duration
}

// WithRecheck sets how often an open stream's session or token is checked
// again. Default: 30 seconds. A value of zero or less keeps the default.
func WithRecheck(every time.Duration) StreamOption {
	return func(s *streamSettings) {
		if every > 0 {
			s.recheck = every
		}
	}
}

// EndWithSession is middleware for long-lived responses, such as
// server-sent event streams: it cancels the request's context, with cause
// [ErrSessionEnded], when the session or API token that authenticated the
// request stops being valid. Put it inside an authentication chain
// ([API.Authenticate], [API.Browser] or [API.Bearer]) and its guard; a
// request without a principal passes through unchanged. The handler must
// return when its context ends, as SSE libraries do.
//
// The session or token is checked before the handler runs, then every
// [WithRecheck] interval and, for sessions, at once when the manager's
// session.Revocations signals (session.WithRevocations; without it only the
// interval applies). Tokens send no signal, so a revoked token ends its
// streams within one interval. A check fails, ending the stream, after
// sign-out or revocation, at expiry or idle timeout, when session.WithCheck
// refuses, when [UserStore.UserByID] no longer returns the user, and on any
// error, a store's included. Checks record no use, so an open stream does not
// keep a session alive, and they do not look at permissions again. A
// rotated session (reauthentication, password change) ends the stream too:
// the browser reconnects with its new cookie. The owner check of a token
// manager is not run again. A request already refused by the first check
// never reaches the handler: it gets 401. When the check itself failed it
// gets 500, or 504 when it timed out (499 when the client had left).
//
// The session cookie is read once, before the handler runs, so the handler
// may change the request's headers.
func (a *API) EndWithSession(opts ...StreamOption) func(http.Handler) http.Handler {
	set := streamSettings{recheck: defaultRecheck}
	for _, o := range opts {
		o(&set)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := identityFrom(r.Context())
			if id == nil {
				next.ServeHTTP(w, r)
				return
			}
			a.stream(w, r, next, id, set.recheck)
		})
	}
}

func (a *API) stream(w http.ResponseWriter, r *http.Request, next http.Handler, id *identity, every time.Duration) {
	// Watch before the first check, so that a sign-out in between is not
	// missed. A token has no signals: its channel stays nil.
	var revoked <-chan struct{}
	if !id.p.FromToken() {
		watch := a.cfg.Sessions.Watch(id.sess)
		defer watch.Close()
		revoked = watch.C
	}
	// Read the cookie now: the handler owns r.Header once it runs, and the
	// checks below run beside it.
	raw, _ := a.cookie.Value(r)
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	if err := a.recheck(ctx, raw, id); err != nil {
		if errors.Is(err, ErrSessionEnded) {
			a.fail(w, r, apperr.New(apperr.CodeUnauthenticated, "sign in required"))
			return
		}
		a.fail(w, r, a.internal("check session", err))
		return
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-revoked:
			case <-tick.C:
			}
			if err := a.recheck(ctx, raw, id); err != nil {
				if ctx.Err() == nil && !errors.Is(err, ErrSessionEnded) {
					a.set.log.WarnContext(ctx, "webapi: ending stream: cannot check its session", "err", err)
				}
				cancel(ErrSessionEnded)
				return
			}
		}
	}()
	// Also on a panic of the handler: no goroutine outlives the request.
	defer func() {
		cancel(nil)
		<-done
	}()
	next.ServeHTTP(w, r.WithContext(ctx))
}

// recheck returns nil while the request's credential and user are good,
// [ErrSessionEnded] when they are refused and another error when that cannot
// be told. raw is the session cookie's value, unused for a token.
func (a *API) recheck(ctx context.Context, raw string, id *identity) error {
	ctx, cancel := context.WithTimeout(ctx, recheckTimeout)
	defer cancel()
	if id.p.FromToken() {
		rec, err := a.cfg.Tokens.Get(ctx, id.p.TokenID)
		switch {
		case errors.Is(err, token.ErrNotFound):
			return ErrSessionEnded
		case err != nil:
			return fmt.Errorf("get token: %w", err)
		case !rec.Active(a.now()):
			return ErrSessionEnded
		}
	} else {
		_, err := a.cfg.Sessions.Validate(ctx, raw)
		if errors.Is(err, session.ErrUnauthorized) {
			return ErrSessionEnded
		}
		if err != nil {
			return fmt.Errorf("validate session: %w", err)
		}
	}
	_, err := a.cfg.Users.UserByID(ctx, id.p.UserID)
	if errors.Is(err, ErrNotFound) {
		return ErrSessionEnded
	}
	if err != nil {
		return fmt.Errorf("load user: %w", err)
	}
	return nil
}
