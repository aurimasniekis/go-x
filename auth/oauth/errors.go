package oauth

import (
	"errors"
	"net/url"
	"strconv"
	"time"
)

// ErrorCode is an OAuth error code as it appears in the "error" parameter
// of a response (RFC 6749 section 5.2, RFC 7591 section 3.2.2 and RFC 8707).
type ErrorCode string

// Error codes returned by the server's protocol methods.
const (
	CodeInvalidRequest          ErrorCode = "invalid_request"
	CodeInvalidClient           ErrorCode = "invalid_client"
	CodeInvalidGrant            ErrorCode = "invalid_grant"
	CodeUnauthorizedClient      ErrorCode = "unauthorized_client"
	CodeUnsupportedGrantType    ErrorCode = "unsupported_grant_type"
	CodeUnsupportedResponseType ErrorCode = "unsupported_response_type"
	CodeInvalidScope            ErrorCode = "invalid_scope"
	CodeInvalidTarget           ErrorCode = "invalid_target"
	CodeAccessDenied            ErrorCode = "access_denied"
	CodeServerError             ErrorCode = "server_error"
	CodeTemporarilyUnavailable  ErrorCode = "temporarily_unavailable"
	CodeInvalidRedirectURI      ErrorCode = "invalid_redirect_uri"
	CodeInvalidClientMetadata   ErrorCode = "invalid_client_metadata"
)

var (
	// ErrNotFound is returned by a [Store] for a record that does not
	// exist, and by [Server.RevokeGrant] for a grant the user does not own.
	ErrNotFound = errors.New("oauth: not found")
	// ErrClientExists is returned by [ManagedClientStore.InsertClient] for
	// an ID that is taken.
	ErrClientExists = errors.New("oauth: client already exists")

	// ErrStoreFull is returned by [Store.PutRequest] when the store holds too
	// many live pending requests. The server answers with a retryable 429.
	ErrStoreFull = errors.New("oauth: too many pending requests")
	// ErrInvalidToken is the only error [Server.Authenticate] returns for
	// a bearer token that must be refused: malformed, unknown, expired,
	// revoked, of the wrong kind or for another resource. Store failures
	// are returned wrapped instead.
	ErrInvalidToken = errors.New("oauth: invalid token")
	// ErrUnknownRequest means a consent handle is unknown, expired or was
	// already used. Returned by [Server.Request] and [Server.Decide].
	ErrUnknownRequest = errors.New("oauth: unknown or expired authorization request")
	// ErrInvalidOption means [New] was given a missing or inconsistent
	// option, such as no issuer or a TTL that is negative.
	ErrInvalidOption = errors.New("oauth: invalid option")
	// ErrInvalidRedirectURI means a redirect URI is not acceptable for
	// registration. It is wrapped by the registration errors.
	ErrInvalidRedirectURI = errors.New("oauth: invalid redirect URI")
)

// Error is an OAuth protocol error, ready to be sent to a client. It never
// contains secrets, and its description is safe to show to users.
//
// Server methods that implement an endpoint return *Error. Its Status is the
// HTTP status for a direct response; for errors of the authorization request
// that may be sent back to the client's redirect URI, RedirectURL is not
// empty.
type Error struct {
	// Code is the OAuth error code.
	Code ErrorCode
	// Description is a short human-readable explanation.
	Description string
	// Status is the HTTP status for a direct response.
	Status int
	// RetryAfter, when positive, is how long the client should wait
	// (rate limits and backoff).
	RetryAfter time.Duration

	redirect string // redirect URI to send the error to, or ""
	state    string
	issuer   string
	cause    error
}

// Error returns the code and the description.
func (e *Error) Error() string {
	if e.Description == "" {
		return "oauth: " + string(e.Code)
	}
	return "oauth: " + string(e.Code) + ": " + e.Description
}

// Unwrap returns the internal cause, such as a store error. The cause is
// never sent to clients.
func (e *Error) Unwrap() error { return e.cause }

// RedirectURL returns the URL to send the user agent to with this error
// (RFC 6749 section 4.1.2.1), or "" when the error must be shown to the user
// instead because the client or redirect URI is not trusted. The URL carries
// the error, its description, the client's state and the issuer (RFC 9207).
func (e *Error) RedirectURL() string {
	if e.redirect == "" {
		return ""
	}
	u, err := url.Parse(e.redirect)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set("error", string(e.Code))
	if e.Description != "" {
		q.Set("error_description", e.Description)
	}
	if e.state != "" {
		q.Set("state", e.state)
	}
	if e.issuer != "" {
		q.Set("iss", e.issuer)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func newError(code ErrorCode, status int, desc string) *Error {
	return &Error{Code: code, Status: status, Description: desc}
}

func badRequest(code ErrorCode, desc string) *Error { return newError(code, 400, desc) }

func internalError(op string, err error) *Error {
	return &Error{Code: CodeServerError, Status: 500, Description: "internal error", cause: wrapOp(op, err)}
}

// asError turns a failure of a change into the protocol error to answer
// with: the *Error it already is, or a server_error with err as its cause.
func asError(err error) *Error {
	if e, ok := errors.AsType[*Error](err); ok {
		return e
	}
	return &Error{Code: CodeServerError, Status: 500, Description: "internal error", cause: err}
}

func rateLimited(after time.Duration) *Error {
	e := newError(CodeTemporarilyUnavailable, 429, "too many requests")
	e.RetryAfter = after
	return e
}

func wrapOp(op string, err error) error {
	return &opError{op: op, err: err}
}

type opError struct {
	op  string
	err error
}

func (e *opError) Error() string { return "oauth: " + e.op + ": " + e.err.Error() }
func (e *opError) Unwrap() error { return e.err }

// maxRetryAfter is the longest Retry-After the server announces.
const maxRetryAfter = 24 * time.Hour

// retryAfterSeconds formats a Retry-After header value, rounding up.
func retryAfterSeconds(d time.Duration) string {
	// Clamp first: adding to a huge duration (ratelimit.Forever, for a
	// zero-rate bucket) would overflow and come out as one second.
	d = min(d, maxRetryAfter)
	secs := int64((d + time.Second - 1) / time.Second)
	secs = max(secs, 1)
	return strconv.FormatInt(secs, 10)
}
