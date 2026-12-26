package apperr

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Code is a stable, machine-readable error code such as "not_found".
// Clients branch on it, so a code's meaning never changes once published.
// Applications may define their own codes; [HTTPStatus] maps codes it does
// not know to 400 Bad Request unless a [ProblemWriter] maps them otherwise.
type Code string

// The built-in codes. The HTTP status each one maps to is in parentheses.
const (
	// CodeInvalid means the request or one of its fields is invalid (422).
	CodeInvalid Code = "validation_failed"
	// CodeNotFound means the addressed resource does not exist (404).
	CodeNotFound Code = "not_found"
	// CodeAlreadyExists means a resource with the same identity exists (409).
	CodeAlreadyExists Code = "already_exists"
	// CodeConflict means the request conflicts with the current state (409).
	CodeConflict Code = "conflict"
	// CodePrecondition means a stated precondition, such as an If-Match
	// version, no longer holds (412).
	CodePrecondition Code = "precondition_failed"
	// CodePreconditionRequired means a write must state a precondition,
	// such as If-Match, and did not (428).
	CodePreconditionRequired Code = "precondition_required"
	// CodeUnauthenticated means credentials are missing or invalid (401).
	CodeUnauthenticated Code = "unauthenticated"
	// CodeReauthRequired means the caller is signed in but must prove a
	// recent authentication again, such as re-entering a password, before
	// this action (401).
	CodeReauthRequired Code = "reauth_required"
	// CodeMFARequired means the action needs multi-factor authentication
	// that the caller has not completed (401).
	CodeMFARequired Code = "mfa_required"
	// CodeForbidden means the caller is known but not allowed (403).
	CodeForbidden Code = "forbidden"
	// CodeRateLimited means the caller sent too many requests (429).
	CodeRateLimited Code = "rate_limited"
	// CodeTooLarge means the request body or an upload exceeds a size limit
	// (413).
	CodeTooLarge Code = "too_large"
	// CodeUnavailable means a dependency is down or overloaded and the
	// request may succeed later (503).
	CodeUnavailable Code = "unavailable"
	// CodeCanceled means the caller gave up: its context was canceled (499,
	// the de facto "client closed request" status).
	CodeCanceled Code = "canceled"
	// CodeDeadlineExceeded means the work ran out of time (504).
	CodeDeadlineExceeded Code = "deadline_exceeded"
	// CodeInternal means an unexpected failure; details belong in the
	// server log, not in the response (500).
	CodeInternal Code = "internal_error"
)

// Sentinel errors, one per built-in code, for matching with [errors.Is]:
// errors.Is(err, ErrNotFound) is true when err, or an error it wraps, is an
// [*Error] with [CodeNotFound]; see [Error.Is]. They carry no useful message
// of their own, so return [New] or [Wrap] errors instead of the sentinels
// themselves, and never modify them.
var (
	// ErrInvalid matches errors with [CodeInvalid].
	ErrInvalid = &Error{Code: CodeInvalid, Message: "apperr: validation_failed"}
	// ErrNotFound matches errors with [CodeNotFound].
	ErrNotFound = &Error{Code: CodeNotFound, Message: "apperr: not_found"}
	// ErrAlreadyExists matches errors with [CodeAlreadyExists].
	ErrAlreadyExists = &Error{Code: CodeAlreadyExists, Message: "apperr: already_exists"}
	// ErrConflict matches errors with [CodeConflict].
	ErrConflict = &Error{Code: CodeConflict, Message: "apperr: conflict"}
	// ErrPrecondition matches errors with [CodePrecondition].
	ErrPrecondition = &Error{Code: CodePrecondition, Message: "apperr: precondition_failed"}
	// ErrPreconditionRequired matches errors with [CodePreconditionRequired].
	ErrPreconditionRequired = &Error{Code: CodePreconditionRequired, Message: "apperr: precondition_required"}
	// ErrUnauthenticated matches errors with [CodeUnauthenticated].
	ErrUnauthenticated = &Error{Code: CodeUnauthenticated, Message: "apperr: unauthenticated"}
	// ErrReauthRequired matches errors with [CodeReauthRequired].
	ErrReauthRequired = &Error{Code: CodeReauthRequired, Message: "apperr: reauth_required"}
	// ErrMFARequired matches errors with [CodeMFARequired].
	ErrMFARequired = &Error{Code: CodeMFARequired, Message: "apperr: mfa_required"}
	// ErrForbidden matches errors with [CodeForbidden].
	ErrForbidden = &Error{Code: CodeForbidden, Message: "apperr: forbidden"}
	// ErrRateLimited matches errors with [CodeRateLimited].
	ErrRateLimited = &Error{Code: CodeRateLimited, Message: "apperr: rate_limited"}
	// ErrTooLarge matches errors with [CodeTooLarge].
	ErrTooLarge = &Error{Code: CodeTooLarge, Message: "apperr: too_large"}
	// ErrUnavailable matches errors with [CodeUnavailable].
	ErrUnavailable = &Error{Code: CodeUnavailable, Message: "apperr: unavailable"}
	// ErrCanceled matches errors with [CodeCanceled].
	ErrCanceled = &Error{Code: CodeCanceled, Message: "apperr: canceled"}
	// ErrDeadlineExceeded matches errors with [CodeDeadlineExceeded].
	ErrDeadlineExceeded = &Error{Code: CodeDeadlineExceeded, Message: "apperr: deadline_exceeded"}
	// ErrInternal matches errors with [CodeInternal].
	ErrInternal = &Error{Code: CodeInternal, Message: "apperr: internal_error"}
)

// FieldError is one problem with one input field.
type FieldError struct {
	// Field names the input, such as "name" or "spec.ports[0]"; empty means
	// the input as a whole.
	Field string `json:"field"`
	// Message says what is wrong. Like [Error.Message] it is shown to
	// clients, so it must not echo secret values.
	Message string `json:"message"`
}

// Error is an application error with a stable code. Message and Fields are
// safe to show to clients; Err is the cause, kept for logs and for
// [errors.Is] and [errors.As], and never shown. An Error must not be
// modified once it is shared between goroutines.
type Error struct {
	// Code classifies the error. An empty code leaves the classification to
	// the errors this one wraps; see [CodeOf].
	Code Code
	// Message is the text clients see.
	Message string
	// Fields lists per-field problems, usually of a [CodeInvalid] error.
	Fields []FieldError
	// RetryAfter, when positive, tells the client how long to wait before
	// retrying; HTTP sends it as the Retry-After header.
	RetryAfter time.Duration
	// Err is the wrapped cause, or nil.
	Err error
}

// New returns an [*Error] with the given code and a message formatted with
// [fmt.Sprintf]. The message is shown to clients.
func New(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Wrap returns an [*Error] with the given code and message that wraps err.
// The message is shown to clients; err is not, but stays reachable through
// [errors.Is] and [errors.As]. A nil err gives an Error without a cause, so
// check err before calling Wrap. Because the message reaches clients, never
// put the cause in it (no "query failed: %v" with err), least of all for
// [CodeInternal] and other 5xx codes: leave the detail to err.
func Wrap(code Code, err error, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Err: err}
}

// WithRetryAfter returns a copy of e with RetryAfter set to d and leaves e
// unchanged, so it is safe on a shared error such as a package-level
// variable:
//
//	return apperr.New(apperr.CodeRateLimited, "slow down").WithRetryAfter(30 * time.Second)
//
// The copy has its own Fields slice and wraps the same cause, so it matches
// the same errors as e by code. A d of zero or less gives a copy that asks
// for no delay of its own; a [ProblemWriter] then applies its default. A nil
// *Error gives nil.
func (e *Error) WithRetryAfter(d time.Duration) *Error {
	if e == nil {
		return nil
	}
	c := *e
	c.Fields = slices.Clone(e.Fields)
	c.RetryAfter = d
	return &c
}

// Error returns the message followed by the cause, "message: cause". With
// no message it uses the code in its place. A nil *Error reports
// "apperr: <nil>".
func (e *Error) Error() string {
	if e == nil {
		return "apperr: <nil>"
	}
	msg := e.Message
	if msg == "" {
		msg = string(e.Code)
	}
	switch {
	case e.Err == nil && msg == "":
		return "apperr: unclassified error"
	case e.Err == nil:
		return msg
	case msg == "":
		return e.Err.Error()
	default:
		return msg + ": " + e.Err.Error()
	}
}

// Is reports whether target is an [*Error] with a non-empty code equal to
// e's code, so errors.Is(err, [ErrNotFound]) matches every error with
// [CodeNotFound] whatever its message, fields or cause. Only the code is
// compared. [errors.Is] applies Is to each error in the chain, so an
// [*Error] wrapping a not-found error also matches [ErrNotFound]; use
// [CodeOf] for the outermost classification. A target without a code
// matches only itself, which [errors.Is] already checks.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && e != nil && t != nil && t.Code != "" && t.Code == e.Code
}

// Unwrap returns the cause, so [errors.Is] and [errors.As] see through an
// Error. A nil *Error has no cause.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// CodeOf classifies err. It returns the code of the outermost [*Error] in
// err's chain that has a non-empty code, so an outer [Wrap] overrides the
// code of what it wraps. Without one it returns [CodeCanceled] for
// [context.Canceled], [CodeDeadlineExceeded] for
// [context.DeadlineExceeded], and [CodeInternal] for any other error.
// CodeOf(nil) is "".
func CodeOf(err error) Code {
	if err == nil {
		return ""
	}
	if e := find(err); e != nil {
		return e.Code
	}
	switch {
	case errors.Is(err, context.Canceled):
		return CodeCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return CodeDeadlineExceeded
	default:
		return CodeInternal
	}
}

// find returns the outermost *Error in err's chain with a non-empty code,
// or nil.
//
// It walks the tree of wrapped errors depth first, covering both
// Unwrap() error and Unwrap() []error, and skips *Error values with an empty
// code, so a coded error in a later branch of a join is still found. Only
// Unwrap methods are followed: a custom As(any) bool method that
// [errors.As] would honor is invisible here, so [CodeOf] does not see it.
func find(err error) *Error {
	switch x := err.(type) { //nolint:errorlint // this walks the whole tree itself, so it must look at each node as is.
	case nil:
		return nil
	case *Error:
		if x == nil {
			return nil
		}
		if x.Code != "" {
			return x
		}
		return find(x.Err)
	case interface{ Unwrap() []error }:
		for _, e := range x.Unwrap() {
			if f := find(e); f != nil {
				return f
			}
		}
	case interface{ Unwrap() error }:
		return find(x.Unwrap())
	}
	return nil
}
