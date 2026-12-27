package webapi

import (
	"context"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
)

// CallerCheck checks that the session or API token that authenticated a
// request still works. [API.Browser], [API.Bearer] and [API.Authenticate] put
// one in the context of every request they find a [Principal] for. Call it
// first in the transaction of a write, so that nothing is stored for a caller
// who signed out, or whose token was revoked, while the request ran.
//
// q is that transaction and must not be nil. The session or token is read
// through it, so it must be in the same database, and its store must implement
// session.TxStore or token.TxStore. On SQLite begin with BEGIN IMMEDIATE.
//
// It returns nil when the credential works, [ErrSessionEnded] when it does
// not, and any other error when that cannot be told. On an error roll back. It
// does not look at the account, its permissions or the scope of a token. It
// writes nothing and calls no audit hook, may be called again when a
// transaction is retried, and is safe for concurrent use if q is.
type CallerCheck func(ctx context.Context, q session.Querier) error

type callerCheckKey struct{}

// CallerCheckFrom returns the [CallerCheck] of the request that ctx belongs
// to. There is none when the API did not authenticate the request.
func CallerCheckFrom(ctx context.Context) (CallerCheck, bool) {
	check, _ := ctx.Value(callerCheckKey{}).(CallerCheck)
	return check, check != nil
}

// ContextWithCallerCheck returns a copy of ctx that carries check. The
// middleware calls it; services need it in tests, or to give the requests they
// authenticate themselves a check. A nil check removes the one ctx has, for
// work that goes on after the request's session may end.
func ContextWithCallerCheck(ctx context.Context, check CallerCheck) context.Context {
	return context.WithValue(ctx, callerCheckKey{}, check)
}

// sessionCheck is the [CallerCheck] of the session whose cookie value is raw.
func (a *API) sessionCheck(raw string) CallerCheck {
	return func(ctx context.Context, q session.Querier) error {
		_, err := a.cfg.Sessions.ValidateTx(ctx, q, raw)
		if errors.Is(err, session.ErrUnauthorized) {
			return ErrSessionEnded
		}
		if err != nil {
			return fmt.Errorf("webapi: validate session: %w", err)
		}
		return nil
	}
}

// tokenCheck is the [CallerCheck] of the API token with the record ID id.
func (a *API) tokenCheck(id string) CallerCheck {
	return func(ctx context.Context, q session.Querier) error {
		_, err := a.cfg.Tokens.ValidateIDTx(ctx, q, id)
		if errors.Is(err, token.ErrInvalid) {
			return ErrSessionEnded
		}
		if err != nil {
			return fmt.Errorf("webapi: validate token: %w", err)
		}
		return nil
	}
}
