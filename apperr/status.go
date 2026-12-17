package apperr

import (
	"net/http"
	"strings"
)

// statusClientClosedRequest is the de facto status for a request whose
// client went away before the answer was ready.
const statusClientClosedRequest = 499

// HTTPStatus returns the HTTP status for code: the status listed next to
// each built-in code, 500 for [CodeInternal] and the empty code, and 400 Bad
// Request for any code it does not know, except that the code [CodeForStatus]
// makes for a 4xx status, such as "method_not_allowed", maps back to that
// status. Use [ProblemWriter.Status] to map
// application-defined codes.
func HTTPStatus(code Code) int {
	switch code {
	case CodeInvalid:
		return http.StatusUnprocessableEntity
	case CodeNotFound:
		return http.StatusNotFound
	case CodeAlreadyExists, CodeConflict:
		return http.StatusConflict
	case CodePrecondition:
		return http.StatusPreconditionFailed
	case CodePreconditionRequired:
		return http.StatusPreconditionRequired
	case CodeUnauthenticated, CodeReauthRequired, CodeMFARequired:
		return http.StatusUnauthorized
	case CodeForbidden:
		return http.StatusForbidden
	case CodeRateLimited:
		return http.StatusTooManyRequests
	case CodeTooLarge:
		return http.StatusRequestEntityTooLarge
	case CodeUnavailable:
		return http.StatusServiceUnavailable
	case CodeCanceled:
		return statusClientClosedRequest
	case CodeDeadlineExceeded:
		return http.StatusGatewayTimeout
	case CodeInternal, "":
		return http.StatusInternalServerError
	default:
		// Codes made by CodeForStatus from a 4xx status map back to it.
		for s := http.StatusBadRequest; s < http.StatusInternalServerError; s++ {
			if t := http.StatusText(s); t != "" && string(code) == snake(t) {
				return s
			}
		}
		return http.StatusBadRequest
	}
}

// CodeForStatus returns the code for an HTTP error status, for example to
// classify a response from another service or an error raised by an HTTP
// framework. Statuses that a built-in code maps to return that code (400
// and 422 both return [CodeInvalid], 409 returns [CodeConflict]). Other
// client errors return their status text in snake case, such as
// "method_not_allowed" for 405, or [CodeInvalid] when the status has no
// text. Other statuses from 500 up return [CodeInternal], and statuses
// below 400 return "".
func CodeForStatus(status int) Code {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return CodeInvalid
	case http.StatusUnauthorized:
		return CodeUnauthenticated
	case http.StatusForbidden:
		return CodeForbidden
	case http.StatusNotFound:
		return CodeNotFound
	case http.StatusConflict:
		return CodeConflict
	case http.StatusPreconditionFailed:
		return CodePrecondition
	case http.StatusPreconditionRequired:
		return CodePreconditionRequired
	case http.StatusRequestEntityTooLarge:
		return CodeTooLarge
	case http.StatusTooManyRequests:
		return CodeRateLimited
	case statusClientClosedRequest:
		return CodeCanceled
	case http.StatusServiceUnavailable:
		return CodeUnavailable
	case http.StatusGatewayTimeout:
		return CodeDeadlineExceeded
	}
	switch {
	case status < http.StatusBadRequest:
		return ""
	case status >= http.StatusInternalServerError:
		return CodeInternal
	}
	if text := http.StatusText(status); text != "" {
		return Code(snake(text))
	}
	return CodeInvalid
}

// statusTitle returns the reason phrase for status, including the
// non-standard 499.
func statusTitle(status int) string {
	if status == statusClientClosedRequest {
		return "Client Closed Request"
	}
	return http.StatusText(status)
}

// snake turns a status text such as "Method Not Allowed" or "I'm a teapot"
// into "method_not_allowed" or "i_m_a_teapot".
func snake(s string) string {
	var b strings.Builder
	gap := false
	for _, r := range strings.ToLower(s) {
		if ('a' <= r && r <= 'z') || ('0' <= r && r <= '9') {
			if gap && b.Len() > 0 {
				b.WriteByte('_')
			}
			gap = false
			b.WriteRune(r)
			continue
		}
		gap = true
	}
	return b.String()
}
