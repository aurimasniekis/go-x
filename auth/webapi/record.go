package webapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/session"
)

// Stored names what a write created, for its audit event. Most writes leave it
// zero: the API knows what they change.
type Stored struct {
	// ID and Name are the ID and username of the account that
	// [UserStore.CreateFederated] created. Every other write leaves them empty.
	ID, Name string
}

// ChangeRecord stores the audit event of a change in the transaction of the
// change, so that both are stored or neither is. With [WithStrictAudit] the API
// puts one in the context of these writes: ReplacePasswordHash (of a password
// change), BeginTOTP, EnableTOTP, DisableTOTP, ReplaceRecoveryCodes,
// UseRecoveryCode and CreateFederated of [UserStore], LinkIdentity and
// UnlinkIdentity of [IdentityLinker], and Revoke of Config.Tokens. A store gets
// it with [ChangeRecordFrom].
//
// Support is optional. A store that does not call it needs no change: the API
// then records the event after the write.
//
// Call it last in the transaction, once per attempt, when the write has changed
// something and nothing but the commit can still fail. Do not call it for a
// write that is refused or changes nothing. On an error roll back and return
// the error, wrapped with %w.
//
// q is that transaction. The event is written through it, so the audit log must
// be in the same database and its sink must implement audit.TxSink; otherwise
// the change fails. The API takes the event as stored when the function given to
// q.AfterCommit runs. It must run after the commit, before the write returns,
// and never for a transaction that rolled back or whose commit failed.
// *sqlitedb.Tx does this; session.NewTxQuerier adapts a *sql.Tx.
//
// A nil q is for a store without a database transaction: the event is recorded
// at once, so call it before making the change, when nothing can refuse it any
// more. Never pass nil while holding a database transaction: the audit log can
// wait forever for the connection the transaction holds.
//
// It may be called again when a transaction is retried. Do not retry after a
// commit whose outcome is unknown. Once the event is stored, further calls do
// nothing and return nil.
type ChangeRecord func(ctx context.Context, q session.TxQuerier, s Stored) error

type changeRecordKey struct{}

// ChangeRecordFrom returns the [ChangeRecord] of the write that ctx belongs to.
// There is none without [WithStrictAudit], for a write the API does not audit,
// such as the rehash at sign-in, for one that takes a change back, and for the
// calls of administrators and the service itself. A store must let these pass.
func ChangeRecordFrom(ctx context.Context) (ChangeRecord, bool) {
	record, _ := ctx.Value(changeRecordKey{}).(ChangeRecord)
	return record, record != nil
}

// ContextWithChangeRecord returns a copy of ctx that carries record. The API
// calls it; services need it in tests of their store, and to remove the record
// for writes of their own. A nil record removes the one ctx has.
func ContextWithChangeRecord(ctx context.Context, record ChangeRecord) context.Context {
	return context.WithValue(ctx, changeRecordKey{}, record)
}

// WithStrictAudit makes a request fail when the audit event of its success
// cannot be stored. Default: off, such a failure is only logged.
//
//   - A change of an account, and the revocation of an API token, is stored
//     together with its event by a store that supports [ChangeRecord]. With any
//     other store the event is recorded after the change, as without this
//     option, and a failure is only logged.
//   - A sign-in, second-factor step, reauthentication or new API token is
//     recorded before the client gets the session or token. When that fails,
//     the session or token is revoked. After a second-factor step or a
//     reauthentication the user has to sign in again, because the old session
//     has been replaced.
//   - Ending sessions never waits for the audit log.
//
// It needs [WithRecorder], or [New] fails with [ErrInvalidOption]. The recorder's
// sink must implement audit.TxSink, and be in the database of the accounts, when
// the store supports [ChangeRecord]. This cannot be checked in advance: every
// such change then fails.
func WithStrictAudit() Option { return func(s *settings) { s.strict = true } }

// successEvent is the audit event of something a request did.
type successEvent struct {
	user    User
	action  string
	target  audit.Target
	details map[string]any
	// created means that the write makes the account, so that only the
	// store's [Stored] can name it.
	created bool
}

// recording tells whether the event of one write was stored with it.
type recording struct {
	stored atomic.Bool
	// written is set once the event went into a transaction.
	written atomic.Bool
}

// committed is for a caller that found the change stored although the write
// failed: an event written into its transaction was committed with it.
func (c *recording) committed() {
	if c.written.Load() {
		c.stored.Store(true)
	}
}

// done reports whether the event is stored, so that the API must not record it
// again.
func (c *recording) done() bool { return c.stored.Load() }

// recordContext returns ctx for a write that r asks for and whose event is s.
// With [WithStrictAudit] it carries the [ChangeRecord] of that write. It names
// the client and the actor as an event recorded by the handler does.
func (a *API) recordContext(ctx context.Context, r *http.Request, s successEvent) (context.Context, *recording) {
	c := &recording{}
	if !a.set.strict {
		return ctx, c
	}
	// Read the request here, not inside the transaction of the write.
	meta := a.metaContext(context.WithoutCancel(r.Context()), r)
	return ContextWithChangeRecord(ctx, func(_ context.Context, q session.TxQuerier, stored Stored) error {
		if c.done() {
			return nil
		}
		e := s
		if e.created {
			e.user = User{ID: stored.ID, Username: stored.Name}
			e.target = audit.Target{Kind: "user", ID: stored.ID}
		}
		actx := actorContext(meta, &e.user)
		ev := audit.Event{Action: e.action, Outcome: audit.OutcomeSuccess, Target: e.target, Details: e.details}
		if q == nil {
			if err := a.set.rec.Record(actx, ev); err != nil {
				return recordError(r, e.action, err)
			}
			c.stored.Store(true)
			return nil
		}
		if err := a.set.rec.RecordTx(actx, q, ev); err != nil {
			return recordError(r, e.action, err)
		}
		c.written.Store(true)
		q.AfterCommit(func() { c.stored.Store(true) })
		return nil
	}), c
}

// recordError is the error a [ChangeRecord] returns for the event of action.
// The sink does not see the request's cancellation or deadline, so a context
// error from it is a failure of this server: unless the request's own context
// is done, the error no longer matches it, and [API.internal] answers 500.
func recordError(r *http.Request, action string, err error) error {
	if r.Context().Err() == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		//nolint:err113,errorlint // hides the context error on purpose
		return fmt.Errorf("webapi: record %s: %v", action, err)
	}
	return fmt.Errorf("webapi: record %s: %w", action, err)
}

// auditSuccess records s. A failure is only logged.
func (a *API) auditSuccess(r *http.Request, s successEvent) {
	a.audit(r, &s.user, s.action, audit.OutcomeSuccess, "", s.target, s.details)
}

// auditHandOut records s, the success of a request that is about to give the
// client a session or a token. With [WithStrictAudit] a failure is returned,
// and the caller takes the session or token back; without, it is only logged.
// The error is always an internal one: the sink does not see the request's
// cancellation or deadline (see [API.record]), so a context error from it is a
// failure of this server.
func (a *API) auditHandOut(r *http.Request, s successEvent) error {
	if !a.set.strict {
		a.auditSuccess(r, s)
		return nil
	}
	if err := a.record(r, &s.user, s.action, audit.OutcomeSuccess, "", s.target, s.details); err != nil {
		return apperr.Wrap(apperr.CodeInternal, fmt.Errorf("webapi: record %s: %w", s.action, err), "something went wrong")
	}
	return nil
}
