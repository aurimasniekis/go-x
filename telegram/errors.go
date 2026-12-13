package telegram

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Errors that New and the methods return, and that *Error matches with
// errors.Is.
var (
	// ErrInvalidToken is returned by New for a token that does not have
	// the "<bot id>:<secret>" shape.
	ErrInvalidToken = errors.New("telegram: malformed bot token")
	// ErrInvalidBaseURL is returned by New for a base URL WithBaseURL does
	// not accept.
	ErrInvalidBaseURL = errors.New("telegram: invalid base URL")
	// ErrInvalidRequest is returned, wrapped, before anything is sent when
	// a parameter is unsafe or impossible: a malformed method name for
	// Call, a webhook URL that is not https or a malformed secret token
	// for SetWebhook, a File without a valid path for Download. Retrying
	// does not help (IsPermanent).
	ErrInvalidRequest = errors.New("telegram: invalid request")
	// ErrTooLarge is returned, wrapped, by Download when the file is
	// larger than the client's limit (WithMaxDownloadSize).
	ErrTooLarge = errors.New("telegram: file is too large")

	// ErrUnauthorized matches an *Error with code 401: the token is wrong
	// or was revoked.
	ErrUnauthorized = errors.New("telegram: unauthorized")
	// ErrForbidden matches an *Error with code 403: the user blocked the
	// bot, or the bot may not write to the chat.
	ErrForbidden = errors.New("telegram: forbidden")
	// ErrConflict matches an *Error with code 409: getUpdates while a
	// webhook is set, or a second getUpdates poller for the same bot.
	ErrConflict = errors.New("telegram: conflict")
	// ErrRateLimited matches an *Error with code 429; RetryAfter says how
	// long to wait.
	ErrRateLimited = errors.New("telegram: too many requests")
	// ErrNotModified matches the *Error Telegram returns when an edit
	// leaves a message as it was ("message is not modified"). Callers that
	// repeat an edit, after a redelivered update say, can treat it as
	// success.
	ErrNotModified = errors.New("telegram: message is not modified")
	// ErrTopicGone matches the *Error Telegram returns when a forum topic
	// does not exist any more ("message thread not found", "TOPIC_DELETED"
	// or "TOPIC_ID_INVALID"). The topic was deleted, so posting to it never
	// succeeds; create a new one. IsTopicGone is the shorthand.
	ErrTopicGone = errors.New("telegram: forum topic not found")
)

// Error is an answer from the Bot API that is not a success: an answer
// with "ok": false, or a response that is not a Bot API answer at all (a
// proxy's error page, a redirect, a body too large to read).
//
// Telegram documents that error codes may change, so prefer errors.Is
// with the ErrX values above, IsPermanent and RetryAfter over comparing
// Code or Description.
type Error struct {
	// Method is the Bot API method ("sendMessage"), or "download" for
	// Download.
	Method string
	// Code is the answer's error_code, or the HTTP status when the answer
	// has none.
	Code int
	// Description is Telegram's text, with the token and other secrets
	// redacted, control characters replaced and the length bounded.
	Description string
	// RetryAfter is how long Telegram asked the bot to wait before the
	// next request (parameters.retry_after, or the Retry-After header),
	// zero when the answer says nothing.
	RetryAfter time.Duration
	// MigrateToChatID is set when a group became a supergroup: repeat the
	// request with this chat ID (parameters.migrate_to_chat_id).
	MigrateToChatID int64
}

// Error formats the error as "telegram: <method>: <code> <description>".
func (e *Error) Error() string {
	if e.Description == "" {
		return fmt.Sprintf("telegram: %s: %d", e.Method, e.Code)
	}
	return fmt.Sprintf("telegram: %s: %d %s", e.Method, e.Code, e.Description)
}

// Is reports whether e matches target: ErrUnauthorized, ErrForbidden,
// ErrConflict and ErrRateLimited by code, ErrNotModified and ErrTopicGone
// by code 400 and their description.
func (e *Error) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.Code == http.StatusUnauthorized
	case ErrForbidden:
		return e.Code == http.StatusForbidden
	case ErrConflict:
		return e.Code == http.StatusConflict
	case ErrRateLimited:
		return e.Code == http.StatusTooManyRequests
	case ErrNotModified:
		return e.Code == http.StatusBadRequest &&
			strings.Contains(strings.ToLower(e.Description), "message is not modified")
	case ErrTopicGone:
		if e.Code != http.StatusBadRequest {
			return false
		}
		d := strings.ToLower(e.Description)
		return strings.Contains(d, "message thread not found") ||
			strings.Contains(d, "topic_deleted") || strings.Contains(d, "topic_id_invalid")
	default:
		return false
	}
}

// IsTopicGone reports whether err says the forum topic a request named
// does not exist (any more): errors.Is(err, ErrTopicGone).
func IsTopicGone(err error) bool { return errors.Is(err, ErrTopicGone) }

// TransportError is a failure below the Bot API: the request could not be
// sent or its response not read (connection refused, TLS, timeout,
// cancellation). Its text never contains the request URL or the token.
// errors.Is matches context.Canceled and context.DeadlineExceeded when the
// context ended the call. Transport errors are temporary (IsPermanent
// returns false), although the request may have reached Telegram.
type TransportError struct {
	// Method is the Bot API method, or "download" for Download.
	Method string
	// Err is the underlying error without the *url.Error that names the
	// URL; when its text still held a secret, a redacted stand-in.
	Err error
}

// Error formats the error as "telegram: <method>: <cause>".
func (e *TransportError) Error() string {
	return "telegram: " + e.Method + ": " + e.Err.Error()
}

// Unwrap returns Err.
func (e *TransportError) Unwrap() error { return e.Err }

// Timeout reports whether the failure was a timeout, including an expired
// context deadline.
func (e *TransportError) Timeout() bool { return isTimeout(e.Err) }

// redactedError stands in for an error whose text contained a secret. It
// keeps what callers branch on: the context error and the timeout flag.
type redactedError struct {
	msg     string
	ctxErr  error
	timeout bool
}

// Error returns the redacted text.
func (e *redactedError) Error() string { return e.msg }

// Timeout reports whether the original error was a timeout.
func (e *redactedError) Timeout() bool { return e.timeout }

// Is matches the context error that ended the call, if any.
func (e *redactedError) Is(target error) bool {
	return e.ctxErr != nil && target == e.ctxErr
}

// isTimeout reports whether err is a timeout or an expired deadline.
func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	te, ok := errors.AsType[interface {
		error
		Timeout() bool
	}](err)
	return ok && te.Timeout()
}

// IsPermanent reports whether repeating the same request cannot succeed:
// ErrInvalidToken and ErrInvalidBaseURL from New, ErrInvalidRequest and
// ErrTooLarge, and an *Error with a 3xx or 4xx code other than 429 (bad
// request, unauthorized, forbidden, not found, conflict, ...). It returns
// false for nil, rate limits, 5xx answers, transport errors and anything it
// does not know; retry those with a backoff.
func IsPermanent(err error) bool {
	if errors.Is(err, ErrInvalidToken) || errors.Is(err, ErrInvalidBaseURL) ||
		errors.Is(err, ErrInvalidRequest) || errors.Is(err, ErrTooLarge) {
		return true
	}
	e, ok := errors.AsType[*Error](err)
	return ok && e.Code >= 300 && e.Code < 500 && e.Code != http.StatusTooManyRequests
}

// RetryAfter reports whether err is a rate-limit answer (code 429) and how
// long Telegram asked the bot to wait. The duration is zero when the
// answer did not say; wait with your own backoff then.
func RetryAfter(err error) (time.Duration, bool) {
	e, ok := errors.AsType[*Error](err)
	if !ok || e.Code != http.StatusTooManyRequests {
		return 0, false
	}
	return e.RetryAfter, true
}
