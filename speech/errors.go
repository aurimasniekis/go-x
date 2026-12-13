package speech

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// Errors shared by every provider. Match them with [errors.Is]; providers
// wrap them in a [*ProviderError] that carries the vendor's code and message.
var (
	// ErrUnauthorized means the credentials are missing, wrong or not
	// allowed to use the service. Retrying cannot help.
	ErrUnauthorized = errors.New("speech: unauthorized")
	// ErrQuotaExceeded means the account's quota or credit is used up.
	// Retrying cannot help.
	ErrQuotaExceeded = errors.New("speech: quota exceeded")
	// ErrInvalidRequest means the provider rejected the request itself: an
	// unsupported audio format, a bad parameter, an oversized chunk.
	// Retrying the same request cannot help.
	ErrInvalidRequest = errors.New("speech: invalid request")
	// ErrRateLimited means the provider is at capacity or throttling this
	// caller. It is temporary: retry later.
	ErrRateLimited = errors.New("speech: rate limited")
	// ErrUnavailable means the provider could not be reached or failed on
	// its side (connection lost, timeout, 5xx). It is temporary.
	ErrUnavailable = errors.New("speech: provider unavailable")
	// ErrSessionEnded means the provider ended the session normally, for
	// example at a time limit or after a long silence. It is not a failure:
	// [Resilient] reconnects on the next audio and never shows it to callers.
	ErrSessionEnded = errors.New("speech: session ended by provider")
	// ErrClosed is returned by stream methods after Close, and by Write
	// after the stream has ended.
	ErrClosed = errors.New("speech: stream closed")
	// ErrStopped is returned by [Take.Finished] for a take cut short with
	// [Take.Stop], for example on barge-in.
	ErrStopped = errors.New("speech: take stopped")
	// ErrExhausted is returned by [Resilient] streams when the primary and
	// the fallback recognizer have both failed. It wraps the last error.
	ErrExhausted = errors.New("speech: all recognizers failed")
	// ErrInvalidOption is wrapped by errors from constructors given an
	// out-of-range option value.
	ErrInvalidOption = errors.New("speech: invalid option")
)

// ProviderError is an error reported by a speech provider. Providers return
// it (or wrap it) for every failure the service reported, so applications
// can log the vendor details and branch on the class with [errors.Is].
//
// Unwrap yields Err when set; otherwise the sentinel implied by Status:
// 401 and 403 are [ErrUnauthorized], 402 is [ErrQuotaExceeded], 429 is
// [ErrRateLimited], other 4xx are [ErrInvalidRequest] and 5xx are
// [ErrUnavailable]. A ProviderError is a plain value; it is safe to share.
type ProviderError struct {
	// Provider is the provider's name, as [Recognizer.Name] reports it.
	Provider string
	// Code is the vendor's error code, if it gave one.
	Code string
	// Message is the vendor's human-readable message.
	Message string
	// Status is the HTTP status of the failed request or handshake, or 0
	// for failures reported inside an open stream.
	Status int
	// Err is the cause, normally one of the sentinel errors above.
	Err error
}

// Error implements error. It never includes credentials.
func (e *ProviderError) Error() string {
	s := "speech"
	if e.Provider != "" {
		s += " " + e.Provider
	}
	if e.Status != 0 {
		s += fmt.Sprintf(": status %d", e.Status)
	}
	if e.Code != "" {
		s += ": " + e.Code
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.Err != nil && e.Code == "" && e.Message == "" {
		s += ": " + e.Err.Error()
	}
	return s
}

// Unwrap returns the cause, see [ProviderError].
func (e *ProviderError) Unwrap() error {
	if e.Err != nil {
		return e.Err
	}
	switch {
	case e.Status == http.StatusUnauthorized, e.Status == http.StatusForbidden:
		return ErrUnauthorized
	case e.Status == http.StatusPaymentRequired:
		return ErrQuotaExceeded
	case e.Status == http.StatusTooManyRequests:
		return ErrRateLimited
	case e.Status >= 500:
		return ErrUnavailable
	case e.Status >= 400:
		return ErrInvalidRequest
	}
	return nil
}

// IsFatal reports whether retrying err cannot help: [ErrUnauthorized],
// [ErrQuotaExceeded] or [ErrInvalidRequest]. It is false for nil and for
// every other error, including unclassified ones, which are treated as
// temporary.
func IsFatal(err error) bool {
	return errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrQuotaExceeded) ||
		errors.Is(err, ErrInvalidRequest)
}

// IsTemporary reports whether retrying after a wait may succeed. It is true
// for [ErrRateLimited], [ErrUnavailable], [ErrSessionEnded] and for any
// error not recognized as fatal, because unclassified transport failures are
// worth another try. It is false for nil, fatal errors ([IsFatal]),
// [ErrClosed] and for context cancellation or deadline errors, which mean
// the caller gave up.
func IsTemporary(err error) bool {
	switch {
	case err == nil, IsFatal(err), errors.Is(err, ErrClosed),
		errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return false
	}
	return true
}
