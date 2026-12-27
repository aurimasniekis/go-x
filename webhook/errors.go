package webhook

import (
	"errors"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Errors returned by this package, wrapped; test with errors.Is. The wrapper
// is an *apperr.Error, so apperr.CodeOf and the HTTP status follow: the code
// of each is given below.
var (
	// ErrSignature means no signature in the header matches the body and
	// secret (apperr.CodeUnauthenticated). [Verify] returns it.
	ErrSignature = errors.New("webhook: signature mismatch")
	// ErrExpired means the signature is valid but its time is further from
	// now than the tolerance, in either direction
	// (apperr.CodeUnauthenticated). [Verify] returns it.
	ErrExpired = errors.New("webhook: signature outside the time tolerance")
	// ErrMalformed means the signature header cannot be parsed, is too long
	// or has too many signatures (apperr.CodeInvalid). [Verify] returns it.
	ErrMalformed = errors.New("webhook: malformed signature header")
	// ErrNotFound means there is no endpoint or delivery with that ID
	// (apperr.CodeNotFound).
	ErrNotFound = errors.New("webhook: not found")
	// ErrVersion means the endpoint changed since the version given to
	// [Hooks.UpdateEndpoint] was read (apperr.CodePrecondition), or no
	// version was given (apperr.CodePreconditionRequired).
	ErrVersion = errors.New("webhook: version mismatch")
	// ErrInvalidEndpoint means an endpoint's URL, description, event patterns
	// or given secret are not acceptable (apperr.CodeInvalid). When the network
	// policy refused the URL, the netpolicy error is wrapped too.
	ErrInvalidEndpoint = errors.New("webhook: invalid endpoint")
	// ErrPolicy means the function of [WithNetworkPolicy] returned an error or
	// panicked while an endpoint was saved, so its URL could not be checked and
	// nothing was stored (apperr.CodeUnavailable). It is not the input's fault.
	ErrPolicy = errors.New("webhook: network policy not available")
	// ErrInvalidEvent means an event has an unusable ID or type, both Data
	// and Body, data that cannot be encoded as JSON, a Body that is not JSON,
	// or a body over [MaxBodySize] (apperr.CodeInvalid).
	ErrInvalidEvent = errors.New("webhook: invalid event")
	// ErrEndpointDisabled means the endpoint named by [Event.EndpointID] is
	// disabled, so nothing was enqueued (apperr.CodeConflict).
	ErrEndpointDisabled = errors.New("webhook: endpoint disabled")
	// ErrDuplicate means an event with the same ID is already stored
	// (apperr.CodeAlreadyExists).
	ErrDuplicate = errors.New("webhook: duplicate event id")
	// ErrInvalidOption means [New], [SchemaFor] or a table method was given
	// an unusable argument.
	ErrInvalidOption = errors.New("webhook: invalid option")
)

// Errors returned (wrapped) by [Install] and [VerifySchema]. They are the sqlitedb
// errors, so a check against either package works.
var (
	// ErrTableMissing means a table does not exist.
	ErrTableMissing = sqlitedb.ErrTableMissing
	// ErrSchemaMismatch means a table exists but its columns differ from
	// [Schema], or it is not a STRICT table.
	ErrSchemaMismatch = sqlitedb.ErrSchemaMismatch
)

func fail(code apperr.Code, err error, msg string) error {
	return apperr.Wrap(code, err, "%s", msg)
}
