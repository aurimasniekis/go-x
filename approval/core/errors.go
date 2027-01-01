package approval

import (
	"errors"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Errors of this package. They are wrapped with context: test with errors.Is.
var (
	// ErrInvalidOption means an option or argument is unusable.
	ErrInvalidOption = errors.New("approval: invalid option")
	// ErrInvalidOperation means an [Operation] cannot be digested: a required
	// field is empty, a value is not plain JSON data or it is too large.
	ErrInvalidOperation = errors.New("approval: invalid operation")
	// ErrInvalidRequirement means a [Requirement] is unusable.
	ErrInvalidRequirement = errors.New("approval: invalid requirement")
	// ErrInvalidVote means a vote or actor argument is unusable.
	ErrInvalidVote = errors.New("approval: invalid vote")
	// ErrNotFound means there is no request with that ID.
	ErrNotFound = errors.New("approval: request not found")
	// ErrNotPending means the request no longer waits for decisions.
	ErrNotPending = errors.New("approval: request is not pending")
	// ErrNotApproved means the request is not in the approved state.
	ErrNotApproved = errors.New("approval: request is not approved")
	// ErrExpired means the request ran out of time.
	ErrExpired = errors.New("approval: request expired")
	// ErrUsed means the approval has no uses left.
	ErrUsed = errors.New("approval: approval already used")
	// ErrMismatch means the operation or scope differs from the approved one.
	ErrMismatch = errors.New("approval: operation or scope does not match the request")
	// ErrSelfApproval means the requester or executor tried to approve.
	ErrSelfApproval = errors.New("approval: requester or executor cannot approve")
	// ErrExcluded means the requirement excludes this actor from approving.
	ErrExcluded = errors.New("approval: actor is excluded from approving")
	// ErrInsufficient means an approval does not meet the current requirement.
	// It is returned together with ErrNotApproved.
	ErrInsufficient = errors.New("approval: approval does not meet the current requirement")
	// ErrInvalidated means a policy change ended the request.
	ErrInvalidated = errors.New("approval: invalidated by a policy change")
	// ErrNotApprover means the actor is not in the approver group.
	ErrNotApprover = errors.New("approval: actor is not an approver")
	// ErrDuplicateVote means the actor's vote already counts.
	ErrDuplicateVote = errors.New("approval: actor has already voted")
	// ErrWrongStep means the request is at another step than the vote is for.
	ErrWrongStep = errors.New("approval: request is at another step")
	// ErrStaleVote means the request changed since the voter saw it.
	ErrStaleVote = errors.New("approval: request changed since the vote's version")
	// ErrNotRequester means someone other than the requester tried to cancel.
	ErrNotRequester = errors.New("approval: only the requester can cancel")
	// ErrTooManyPending means the requester is at the pending request limit.
	ErrTooManyPending = errors.New("approval: too many pending requests")
	// ErrWaitTimeout means [Manager.Wait] gave up with the request pending.
	ErrWaitTimeout = errors.New("approval: timed out waiting for a decision")
	// ErrConflict means a request changed since it was read. Stores return it
	// from Save; the [Manager] reads again and retries.
	ErrConflict = errors.New("approval: request changed concurrently")
	// ErrTxUnsupported means a Tx method was called and the store does not
	// implement [TxStore]. Nothing was written.
	ErrTxUnsupported = errors.New("approval: store does not support transactions")
	// ErrCorrupt means a stored request cannot be trusted: for example its
	// operation no longer has the stored digest.
	ErrCorrupt = errors.New("approval: stored request is corrupt")
)

var (
	// ErrTableMissing means a table does not exist.
	ErrTableMissing = sqlitedb.ErrTableMissing
	// ErrSchemaMismatch means a table exists but differs from the expected one.
	ErrSchemaMismatch = sqlitedb.ErrSchemaMismatch
)
