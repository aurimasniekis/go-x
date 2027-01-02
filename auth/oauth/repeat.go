package oauth

import (
	"context"
	"errors"
	"time"
)

// Limits of [WithRefreshRepeat].
const (
	// MaxRefreshRepeatWindow is the longest window [WithRefreshRepeat]
	// accepts.
	MaxRefreshRepeatWindow = 24 * time.Hour
	// RefreshRepeatOverlap is how long after its rotation a refresh token is
	// accepted again although its replacement is already in use.
	RefreshRepeatOverlap = 10 * time.Second
	// RefreshRepeatLimit is how often one refresh token is accepted again.
	// A further repeat is refused; see [WithRefreshRepeat] for whether it
	// also revokes the grant.
	RefreshRepeatLimit = 20
)

const (
	// reasonRepeated is the reason of the reuse event for a second refresh
	// token of one rotation.
	reasonRepeated = "repeated_refresh"
	// replacementRetry is how often one process tries to record the first
	// use of one access token.
	replacementRetry = time.Second
)

// RefreshRepeatStore is the optional interface of a [Store] that can accept a
// used refresh token again; [WithRefreshRepeat] requires it. [MemoryStore]
// implements it; package oauthtest checks an implementation.
//
// Implementing it promises that the store keeps [TokenRecord.ParentID],
// [TokenRecord.RepeatUntil], [TokenRecord.Repeats],
// [TokenRecord.ReplacementUsedAt] and [TokenRecord.ReplacementID], and that
// [Store.Purge] keeps an expired refresh token with Repeats above zero while
// an unexpired, unused refresh token has it as ParentID.
//
// Every method must be safe for concurrent use and, except
// MarkReplacementUsed, atomic across processes sharing the database: one
// conditional UPDATE of one row does it. The id arguments are
// [TokenRecord.ID] values.
//
// The Tx forms have the semantics of the plain ones in the caller's
// transaction, under the rules of [TxStore]. A store that does not implement
// TxStore returns [ErrTxUnsupported] from them. A database that fails a
// transaction over a concurrent update (serialization error) needs a
// transactor that runs it again.
type RefreshRepeatStore interface {
	// RotateRefresh is [Store.MarkRefreshUsed] that also sets RepeatUntil,
	// in the same step. It reports true to exactly one caller, and changes
	// nothing for a token that was already used. It returns ErrNotFound for
	// an unknown ID.
	RotateRefresh(ctx context.Context, id string, at, repeatUntil time.Time) (first bool, err error)
	// ClaimRepeat adds one to Repeats and reports true when at is before
	// RepeatUntil, Repeats is below limit, ReplacementID is empty, and
	// either ReplacementUsedAt is unset or UsedAt is after overlapFrom.
	// Otherwise it changes nothing and reports false. It returns
	// ErrNotFound for an unknown ID.
	ClaimRepeat(ctx context.Context, id string, at, overlapFrom time.Time, limit int) (bool, error)
	// AdoptReplacement makes id the ReplacementID of the token parentID,
	// and sets its ReplacementUsedAt to at if unset, when ReplacementID is
	// empty or already id: then it reports true. With another ID there it
	// changes nothing and reports false. It returns ErrNotFound for an
	// unknown parent.
	AdoptReplacement(ctx context.Context, parentID, id string, at time.Time) (bool, error)
	// MarkReplacementUsed sets ReplacementUsedAt of the token parentID and
	// then UsedAt of the token id, each to at and only if unset. Missing
	// tokens are not an error. Two separate statements are enough in this
	// order. Only [Server.Authenticate] calls it, so it has no Tx form.
	MarkReplacementUsed(ctx context.Context, parentID, id string, at time.Time) error

	// RotateRefreshTx is RotateRefresh in the caller's transaction.
	RotateRefreshTx(ctx context.Context, q Querier, id string, at, repeatUntil time.Time) (first bool, err error)
	// ClaimRepeatTx is ClaimRepeat in the caller's transaction.
	ClaimRepeatTx(ctx context.Context, q Querier, id string, at, overlapFrom time.Time, limit int) (bool, error)
	// AdoptReplacementTx is AdoptReplacement in the caller's transaction.
	AdoptReplacementTx(ctx context.Context, q Querier, parentID, id string, at time.Time) (bool, error)
}

// repeatWriter is the part of a [RefreshRepeatStore] a change goes through.
type repeatWriter interface {
	RotateRefresh(ctx context.Context, id string, at, repeatUntil time.Time) (bool, error)
	ClaimRepeat(ctx context.Context, id string, at, overlapFrom time.Time, limit int) (bool, error)
	AdoptReplacement(ctx context.Context, parentID, id string, at time.Time) (bool, error)
}

// repeatTxView is a [RefreshRepeatStore] bound to one transaction.
type repeatTxView struct {
	st RefreshRepeatStore
	q  Querier
}

// RotateRefresh calls RotateRefreshTx.
func (v repeatTxView) RotateRefresh(ctx context.Context, id string, at, repeatUntil time.Time) (bool, error) {
	return v.st.RotateRefreshTx(ctx, v.q, id, at, repeatUntil)
}

// ClaimRepeat calls ClaimRepeatTx.
func (v repeatTxView) ClaimRepeat(ctx context.Context, id string, at, overlapFrom time.Time, limit int) (bool, error) {
	return v.st.ClaimRepeatTx(ctx, v.q, id, at, overlapFrom, limit)
}

// AdoptReplacement calls AdoptReplacementTx.
func (v repeatTxView) AdoptReplacement(ctx context.Context, parentID, id string, at time.Time) (bool, error) {
	return v.st.AdoptReplacementTx(ctx, v.q, parentID, id, at)
}

// adopt claims for the unused refresh token rec that it is the one of its
// rotation to be exchanged, and reports false when another one was. It also
// runs with [WithRefreshRepeat] off, so that pairs handed out before stay
// told apart.
func (c change[S]) adopt(ctx context.Context, rec TokenRecord, now time.Time) (bool, *Error) {
	if !rec.UsedAt.IsZero() || rec.ParentID == "" || c.repeats == nil {
		return true, nil
	}
	ok, err := c.repeats.AdoptReplacement(ctx, rec.ParentID, rec.ID, now)
	switch {
	case errors.Is(err, ErrNotFound):
		// The parent was purged, which it is only without repeats.
		return true, nil
	case err != nil:
		return false, internalError("adopt replacement", err)
	}
	return ok, nil
}

// rotate marks the unused refresh token id used and reports whether this call
// did it. With [WithRefreshRepeat] it also opens the window for a repeat.
func (c change[S]) rotate(ctx context.Context, id string, now time.Time) (bool, *Error) {
	var first bool
	var err error
	if window := c.s.cfg.refreshRepeat; window > 0 {
		first, err = c.repeats.RotateRefresh(ctx, id, now, now.Add(window))
	} else {
		first, err = c.st.MarkRefreshUsed(ctx, id, now)
	}
	if err != nil {
		return false, internalError("mark refresh used", err)
	}
	return first, nil
}

// repeatOutcome says what to do with a used refresh token.
type repeatOutcome int

const (
	// repeatReused ends the grant.
	repeatReused repeatOutcome = iota
	// repeatAccepted issues another pair.
	repeatAccepted
	// repeatOverLimit refuses and keeps the grant: the limit is spent and the
	// rotation is less than RefreshRepeatOverlap old.
	repeatOverLimit
)

// repeat decides about the used refresh token rec, found under digests, and
// counts an accepted repeat. It returns the record, read again when rec did
// not yet show the first use. Anything it does not accept is a reuse, except a
// request that the limit stands against within [RefreshRepeatOverlap] of the
// rotation: that one is refused and the grant kept.
func (c change[S]) repeat(ctx context.Context, digests [][]byte, rec TokenRecord, now time.Time) (TokenRecord, repeatOutcome, *Error) {
	window := c.s.cfg.refreshRepeat
	if window <= 0 {
		return rec, repeatReused, nil
	}
	reread := func() (TokenRecord, error) {
		return find(digests, func(d []byte) (TokenRecord, error) { return c.st.TokenByDigest(ctx, d) })
	}
	if rec.UsedAt.IsZero() {
		// Another request rotated it since it was read.
		cur, err := reread()
		if errors.Is(err, ErrNotFound) {
			return rec, repeatReused, nil
		}
		if err != nil {
			return rec, repeatReused, internalError("get token", err)
		}
		rec = cur
	}
	// Past the refresh TTL a new pair, counted from the first use, would
	// already have expired.
	if !now.Before(rec.UsedAt.Add(min(window, c.s.cfg.ttls.Refresh))) {
		return rec, repeatReused, nil
	}
	overlapFrom := now.Add(-RefreshRepeatOverlap)
	ok, err := c.repeats.ClaimRepeat(ctx, rec.ID, now, overlapFrom, RefreshRepeatLimit)
	if err != nil {
		return rec, repeatReused, internalError("claim repeat", err)
	}
	if ok {
		return rec, repeatAccepted, nil
	}
	cur, err := reread()
	if errors.Is(err, ErrNotFound) {
		return rec, repeatReused, nil
	}
	if err != nil {
		return rec, repeatReused, internalError("get token", err)
	}
	// Only a burst of parallel requests is spared, which arrives within the
	// overlap. Later the same request may be the honest client's one attempt
	// after somebody else spent the limit, and must be noticed.
	burst := cur.Repeats >= RefreshRepeatLimit && now.Before(cur.RepeatUntil) && cur.ReplacementID == "" &&
		cur.UsedAt.After(overlapFrom)
	if burst {
		return cur, repeatOverLimit, nil
	}
	return cur, repeatReused, nil
}

// markReplacementUsed records the first use of the access token rec, which
// closes the refresh token it replaced. A failed write goes to
// [WithErrorHook] and is tried again by a later call.
func (s *Server[S]) markReplacementUsed(ctx context.Context, rec TokenRecord, now time.Time) {
	rs, ok := s.st.(RefreshRepeatStore)
	if !ok || !s.replaced.claim(rec.ID, now, replacementRetry) {
		return
	}
	// A caller that hangs up must not lose the write: the claim above keeps
	// the next calls from trying again at once.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	if err := rs.MarkReplacementUsed(wctx, rec.ParentID, rec.ID, now); err != nil {
		s.reportError(ctx, "mark_replacement_used", err)
	}
}
