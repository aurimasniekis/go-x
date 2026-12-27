package webapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/aurimasniekis/go-x/auth/session"
)

// ErrAccountChanged is what a [ChangeCheck] returns when the session that asks
// for a change has ended or the account is no longer as the request relied on.
// A store returns it, wrapped or not, and stores nothing. The API then answers
// 401 unauthenticated and audits the failure with the reason account_changed.
var ErrAccountChanged = errors.New("webapi: the account changed during the request")

// ChangeCheck checks that a change of an account may still be stored. The API
// puts one in the context of the writes a signed-in user asks for: those of
// [UserStore] and [IdentityLinker], and Issue and Revoke of Config.Tokens. A
// store gets it with [ChangeCheckFrom] and calls it inside the transaction of
// the write, before it compares or writes anything. The store of the token
// manager does so in Insert and Revoke, with the account of the token's owner.
//
// The token manager hands the same context to the functions of
// token.WithOwnerCheck and token.WithAudit. One of them that writes to a store
// which calls the check removes it first, with
// [ContextWithChangeCheck](ctx, nil).
//
// q is that transaction. The sessions are read through it, so they must be in
// the same database and their store must implement session.TxStore; otherwise
// the check fails with an error that is not [ErrAccountChanged]. A nil q is
// for a store without a database transaction: the session is then read as
// session.Manager.Validate does. Never pass nil while holding a database
// transaction: the read can wait for the connection the transaction holds.
//
// now is the account as read in the transaction, locked against other writers
// (SQLite: BEGIN IMMEDIATE; PostgreSQL: SELECT ... FOR UPDATE), with
// PasswordHash, TOTPEnabled and TOTPSecret. Pass the zero User for an account
// that is missing or disabled.
//
// It returns nil when the change may be stored, [ErrAccountChanged] when not,
// and any other error when that cannot be told. On an error the store rolls
// back and returns it, wrapped or not. A ChangeCheck writes nothing, may be
// called again when a transaction is retried, and is safe for concurrent use
// if q is.
type ChangeCheck func(ctx context.Context, q session.Querier, now User) error

type changeCheckKey struct{}

// ChangeCheckFrom returns the [ChangeCheck] of the write that ctx belongs to.
// There is none, and nothing to check, for a write no session asked for, such
// as the rehash at sign-in, the revocation of a token the API refuses after
// storing it, or a call by an administrator or the service itself. A store
// must let these pass.
func ChangeCheckFrom(ctx context.Context) (ChangeCheck, bool) {
	check, _ := ctx.Value(changeCheckKey{}).(ChangeCheck)
	return check, check != nil
}

// ContextWithChangeCheck returns a copy of ctx that carries check. The API
// calls it before each account and API token write a signed-in user asks for;
// services need it in tests of their store, and to remove the check for writes
// of their own. A nil check removes the one ctx has.
func ContextWithChangeCheck(ctx context.Context, check ChangeCheck) context.Context {
	return context.WithValue(ctx, changeCheckKey{}, check)
}

// changeContext returns ctx for a write that r's session asks for: it carries
// the check that the session is still live and the account still as in was.
func (a *API) changeContext(ctx context.Context, r *http.Request, was relied) context.Context {
	raw, _ := a.cookie.Value(r)
	return ContextWithChangeCheck(ctx, func(ctx context.Context, q session.Querier, now User) error {
		var err error
		if q == nil {
			_, err = a.cfg.Sessions.Validate(ctx, raw)
		} else {
			_, err = a.cfg.Sessions.ValidateTx(ctx, q, raw)
		}
		if errors.Is(err, session.ErrUnauthorized) {
			return ErrAccountChanged
		}
		if err != nil {
			return fmt.Errorf("webapi: validate session: %w", err)
		}
		// The zero User, of a missing or disabled account, matches nobody.
		if now.ID != was.user.ID {
			return ErrAccountChanged
		}
		return a.unchanged(ctx, was, now)
	})
}
