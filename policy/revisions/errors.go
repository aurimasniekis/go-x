package revisions

import (
	"errors"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Errors returned (wrapped) by this package; test with [errors.Is].
var (
	// ErrInvalidOption means an invalid argument or option: a name, author,
	// note or number out of its bounds, a nil database or validator, a table
	// name, or a Querier that cannot be a transaction.
	ErrInvalidOption = errors.New("revisions: invalid option")
	// ErrNotFound means the name has no revision of that number: it was
	// never appended, or [Store.Prune] deleted it.
	ErrNotFound = errors.New("revisions: revision not found")
	// ErrNotActive means no revision of the name is active, also when the
	// name is unknown.
	ErrNotActive = errors.New("revisions: no active revision")
	// ErrConflict means the expected latest or active number, or the expected
	// sequence, is no longer the stored one: someone else wrote in between.
	ErrConflict = errors.New("revisions: conflicting change")
	// ErrUnchanged is returned by [Store.Load] when the active revision has
	// the sequence and digest the caller already has.
	ErrUnchanged = errors.New("revisions: unchanged")
	// ErrInvalidDocument means the [Validator] refused a document. The error
	// wraps the Validator's error too.
	ErrInvalidDocument = errors.New("revisions: invalid document")
	// ErrTooLarge means a document is larger than [WithMaxContentSize] allows.
	ErrTooLarge = errors.New("revisions: document too large")
	// ErrCorrupt means a stored revision does not match its digest, the active
	// revision is missing or a head holds an impossible value: the rows were
	// changed by something else. Not every such change is noticed.
	ErrCorrupt = errors.New("revisions: corrupt revision")
	// ErrRegressed is returned by a [Client.Loader] when the server holds an
	// older revision than the caller, or another one under the same sequence,
	// as after a restored backup.
	ErrRegressed = errors.New("revisions: source went back")
	// ErrFollowerLimit means a report would add a follower past
	// [WithMaxFollowers] or [WithMaxFollowedNames].
	ErrFollowerLimit = errors.New("revisions: follower limit reached")
	// ErrForbidden means the server refused the caller of a [Client].
	ErrForbidden = errors.New("revisions: forbidden")
	// ErrResponse means a [Client] got an answer that a [Handler] does not
	// give, or that reports a failure of the server.
	ErrResponse = errors.New("revisions: unexpected response")
)

// Errors returned (wrapped) by [Install] and [Verify]. They are the sqlitedb
// errors, so a check against either package works.
var (
	// ErrTableMissing means a table does not exist.
	ErrTableMissing = sqlitedb.ErrTableMissing
	// ErrSchemaMismatch means a table exists but its columns differ from
	// [Schema], or it is not a STRICT table.
	ErrSchemaMismatch = sqlitedb.ErrSchemaMismatch
)
