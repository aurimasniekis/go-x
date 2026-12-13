package core

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrorKind classifies a provider failure so callers and routers can
// decide what to do without parsing messages.
type ErrorKind string

// The error kinds.
const (
	// ErrorKindInvalidRequest: the provider rejected the request as
	// malformed. Retrying unchanged cannot help.
	ErrorKindInvalidRequest ErrorKind = "invalid_request"
	// ErrorKindAuthentication: the credentials are missing or wrong.
	ErrorKindAuthentication ErrorKind = "authentication"
	// ErrorKindPermission: the credentials lack access to the resource.
	ErrorKindPermission ErrorKind = "permission"
	// ErrorKindNotFound: the model or endpoint does not exist.
	ErrorKindNotFound ErrorKind = "not_found"
	// ErrorKindRateLimited: too many requests or tokens; see
	// [Error.RetryAfter].
	ErrorKindRateLimited ErrorKind = "rate_limited"
	// ErrorKindOverloaded: the provider is temporarily out of capacity.
	ErrorKindOverloaded ErrorKind = "overloaded"
	// ErrorKindContextLength: the prompt (or prompt plus output) is too
	// long for the model.
	ErrorKindContextLength ErrorKind = "context_length"
	// ErrorKindContentFilter: a safety system blocked the request or
	// response.
	ErrorKindContentFilter ErrorKind = "content_filter"
	// ErrorKindQuotaExhausted: the account has no balance or quota left.
	ErrorKindQuotaExhausted ErrorKind = "quota_exhausted"
	// ErrorKindUnsupported: the provider or model cannot do what was
	// asked.
	ErrorKindUnsupported ErrorKind = "unsupported"
	// ErrorKindUpstream: the provider failed (5xx) for its own reasons.
	ErrorKindUpstream ErrorKind = "upstream"
	// ErrorKindTimeout: a deadline passed or the stream went idle.
	ErrorKindTimeout ErrorKind = "timeout"
	// ErrorKindCanceled: the caller's context was canceled.
	ErrorKindCanceled ErrorKind = "canceled"
	// ErrorKindProtocol: the provider's reply was malformed or a stream
	// ended without completing.
	ErrorKindProtocol ErrorKind = "protocol"
	// ErrorKindNetwork: the connection failed before a reply arrived.
	ErrorKindNetwork ErrorKind = "network"
)

// Err returns the sentinel error for k, the one an [*Error] of kind k
// matches with [errors.Is]. It is useful when kinds are data, for example
// in tables.
func (k ErrorKind) Err() error { return kindError(k) }

// kindError is the type behind the Err* variables; [Error.Is] matches
// it by kind.
type kindError ErrorKind

func (s kindError) Error() string { return "core: " + strings.ReplaceAll(string(s), "_", " ") }

// Sentinels for [errors.Is]. An [*Error] matches the sentinel of its Kind.
var (
	ErrInvalidRequest error = kindError(ErrorKindInvalidRequest)
	ErrAuthentication error = kindError(ErrorKindAuthentication)
	ErrPermission     error = kindError(ErrorKindPermission)
	ErrNotFound       error = kindError(ErrorKindNotFound)
	ErrRateLimited    error = kindError(ErrorKindRateLimited)
	ErrOverloaded     error = kindError(ErrorKindOverloaded)
	ErrContextLength  error = kindError(ErrorKindContextLength)
	ErrContentFilter  error = kindError(ErrorKindContentFilter)
	ErrQuotaExhausted error = kindError(ErrorKindQuotaExhausted)
	ErrUnsupported    error = kindError(ErrorKindUnsupported)
	ErrUpstream       error = kindError(ErrorKindUpstream)
	ErrTimeout        error = kindError(ErrorKindTimeout)
	ErrCanceled       error = kindError(ErrorKindCanceled)
	ErrProtocol       error = kindError(ErrorKindProtocol)
	ErrNetwork        error = kindError(ErrorKindNetwork)
)

// Error is a classified provider failure. Providers return it (possibly
// wrapped) from Generate and from the error half of Stream. It is safe to
// read concurrently once returned.
//
// Match a kind with errors.Is(err, core.ErrRateLimited); read details with
// errors.As. The message is scrubbed of credentials by adapters (see
// [Scrub]).
type Error struct {
	// Kind classifies the failure.
	Kind ErrorKind
	// Provider is the [Provider.Name] that failed.
	Provider string
	// Status is the HTTP status, or zero when there was none.
	Status int
	// Type is the provider's own error type or code, if it sent one.
	Type string
	// Message is the provider's message, scrubbed.
	Message string
	// RetryAfter is how long the provider asked callers to wait; zero
	// when it did not say.
	RetryAfter time.Duration
	// Executed is true when the provider may already have processed the
	// request (for example a timeout after the request was sent), so
	// repeating it could do the work twice. Routers retry such failures
	// only when explicitly told to.
	Executed bool
	// Err is the underlying error, such as a network error.
	Err error
}

// Error implements error.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("llm")
	if e.Provider != "" {
		b.WriteString(" " + e.Provider)
	}
	b.WriteString(": " + strings.ReplaceAll(string(e.Kind), "_", " "))
	if e.Status != 0 {
		b.WriteString(" (HTTP " + strconv.Itoa(e.Status) + ")")
	}
	if e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	if e.Err != nil {
		b.WriteString(": " + e.Err.Error())
	}
	return b.String()
}

// Unwrap returns the underlying error.
func (e *Error) Unwrap() error { return e.Err }

// Is reports whether target is the sentinel for e's kind.
func (e *Error) Is(target error) bool {
	s, ok := target.(kindError)
	return ok && ErrorKind(s) == e.Kind
}

// Retryable reports whether repeating the request unchanged may succeed:
// the kind is transient (rate limited, overloaded, upstream, network,
// timeout) and the request was not possibly executed. A failure with
// Executed set is never Retryable; a router may still choose to retry it.
func (e *Error) Retryable() bool {
	if e.Executed {
		return false
	}
	switch e.Kind {
	case ErrorKindRateLimited, ErrorKindOverloaded, ErrorKindUpstream, ErrorKindNetwork, ErrorKindTimeout:
		return true
	case ErrorKindInvalidRequest, ErrorKindAuthentication, ErrorKindPermission, ErrorKindNotFound,
		ErrorKindContextLength, ErrorKindContentFilter, ErrorKindQuotaExhausted, ErrorKindUnsupported,
		ErrorKindCanceled, ErrorKindProtocol:
		return false
	}
	return false
}

// KindForStatus maps an HTTP status to the [ErrorKind] it usually means.
// Adapters refine the result with the provider's own error type (a 400
// "prompt is too long" is [ErrorKindContextLength], a 429 "insufficient
// quota" is [ErrorKindQuotaExhausted]). Statuses below 400 map to
// [ErrorKindProtocol].
func KindForStatus(status int) ErrorKind {
	switch {
	case status == http.StatusUnauthorized:
		return ErrorKindAuthentication
	case status == http.StatusForbidden:
		return ErrorKindPermission
	case status == http.StatusNotFound:
		return ErrorKindNotFound
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return ErrorKindTimeout
	case status == http.StatusTooManyRequests:
		return ErrorKindRateLimited
	case status == http.StatusServiceUnavailable || status == 529:
		return ErrorKindOverloaded
	case status == http.StatusRequestEntityTooLarge:
		return ErrorKindContextLength
	case status == http.StatusPaymentRequired:
		return ErrorKindQuotaExhausted
	case status >= 500:
		return ErrorKindUpstream
	case status >= 400:
		return ErrorKindInvalidRequest
	default:
		return ErrorKindProtocol
	}
}

// ParseRetryAfter parses a Retry-After header value, either whole seconds
// (a non-negative integer, as RFC 9110 defines it) or an HTTP date, relative to now. It returns false when the value is
// empty, malformed or not in the future.
func ParseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if secs, err := strconv.ParseUint(value, 10, 64); err == nil {
		if secs > 1e9 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	t, err := http.ParseTime(value)
	if err != nil || !t.After(now) {
		return 0, false
	}
	return t.Sub(now), true
}

// Scrub replaces every non-empty secret in s with "[redacted]". Adapters
// use it so a key echoed by an error body never reaches callers.
func Scrub(s string, secrets ...string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	return s
}

// Severity says how badly a [Loss] affects a request.
type Severity string

// The loss severities.
const (
	// SeverityApproximate: the feature was carried approximately.
	SeverityApproximate Severity = "approximate"
	// SeverityDrop: the feature was dropped and the call went on.
	SeverityDrop Severity = "drop"
	// SeverityReject: the feature cannot be carried and the call should
	// not proceed unless [Request.AllowLosses] is set.
	SeverityReject Severity = "reject"
)

// Loss records a request feature the provider could not carry exactly.
type Loss struct {
	// Feature names the feature, such as "response_format.json_schema".
	Feature string `json:"feature"`
	// Detail explains what happened.
	Detail string `json:"detail,omitempty"`
	// Severity says how serious it is.
	Severity Severity `json:"severity"`
}

// LossError is returned when a request needs features the provider cannot
// carry and [Request.AllowLosses] is not set. It lists every loss.
type LossError struct {
	// Losses are the losses found, at least one of them
	// [SeverityReject].
	Losses []Loss
}

// Error implements error.
func (e *LossError) Error() string {
	parts := make([]string, 0, len(e.Losses))
	for _, l := range e.Losses {
		parts = append(parts, fmt.Sprintf("%s (%s)", l.Feature, l.Severity))
	}
	return "llm: request cannot be carried exactly: " + strings.Join(parts, ", ")
}

// Is makes a [*LossError] match [ErrUnsupported].
func (e *LossError) Is(target error) bool { return target == ErrUnsupported }

// CheckLosses returns a [*LossError] when losses contains a
// [SeverityReject] loss and allow is false; otherwise nil. Adapters call it
// with [Request.AllowLosses].
func CheckLosses(losses []Loss, allow bool) error {
	if allow {
		return nil
	}
	for _, l := range losses {
		if l.Severity == SeverityReject {
			return &LossError{Losses: losses}
		}
	}
	return nil
}
