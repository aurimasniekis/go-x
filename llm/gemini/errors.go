package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
)

// wireError is the error object of the API, in an HTTP error body or in a
// stream chunk.
type wireError struct {
	Code    int               `json:"code"`
	Message string            `json:"message"`
	Status  string            `json:"status"`
	Details []json.RawMessage `json:"details"`
}

// scrubbed is an error whose text has been scrubbed of credentials; it
// keeps the original for errors.Is and errors.As.
type scrubbed struct {
	msg string
	err error
}

func (s *scrubbed) Error() string { return s.msg }
func (s *scrubbed) Unwrap() error { return s.err }

// transportError classifies a failure to reach the API or to read its reply.
// sent says that the request is known to have been sent, so a failure is
// ambiguous.
func (c *Client) transportError(ctx context.Context, err error, secrets []string, sent bool) *core.Error {
	e := &core.Error{Provider: providerName, Err: &scrubbed{msg: core.Scrub(err.Error(), secrets...), err: err}}
	switch {
	case errors.Is(context.Cause(ctx), errIdle):
		e.Kind, e.Executed, e.Message = core.ErrorKindTimeout, true, "the stream was idle for too long"
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded):
		e.Kind, e.Executed = core.ErrorKindTimeout, true
	case ctx.Err() != nil || errors.Is(err, context.Canceled):
		e.Kind, e.Executed = core.ErrorKindCanceled, sent
	default:
		e.Kind = core.ErrorKindNetwork
		e.Executed = sent || !notSent(err)
	}
	return e
}

// notSent reports whether err means the connection was never made.
func notSent(err error) bool {
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Op == "dial" {
		return true
	}
	var de *net.DNSError
	return errors.As(err, &de)
}

// httpError turns a non-2xx response into an error.
func (c *Client) httpError(resp *http.Response, secrets []string) *core.Error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var env struct {
		Error *wireError `json:"error"`
	}
	we := &wireError{}
	if json.Unmarshal(body, &env) == nil && env.Error != nil {
		we = env.Error
	} else if text := strings.TrimSpace(string(body)); text != "" {
		we.Message = text[:min(len(text), 512)]
	}
	return c.apiError(resp.StatusCode, we, resp.Header.Get("Retry-After"), secrets)
}

// apiError classifies an API error. status is the HTTP status, or the code in
// the error object for an error sent inside a stream.
func (c *Client) apiError(status int, we *wireError, retryAfter string, secrets []string) *core.Error {
	if status == 0 {
		status = we.Code
	}
	e := &core.Error{
		Provider: providerName, Status: status, Type: we.Status,
		Message: core.Scrub(we.Message, secrets...),
		Kind:    kindOf(status, we),
	}
	if e.Kind == core.ErrorKindTimeout {
		e.Executed = true
	}
	if d, ok := core.ParseRetryAfter(retryAfter, c.clock()); ok {
		e.RetryAfter = d
	} else if d, ok := retryDelay(we.Details); ok {
		e.RetryAfter = d
	}
	return e
}

func kindOf(status int, we *wireError) core.ErrorKind {
	kind := core.KindForStatus(status)
	switch we.Status {
	case "INVALID_ARGUMENT":
		kind = core.ErrorKindInvalidRequest
	case "FAILED_PRECONDITION", "PERMISSION_DENIED":
		kind = core.ErrorKindPermission
	case "UNAUTHENTICATED":
		kind = core.ErrorKindAuthentication
	case "NOT_FOUND":
		kind = core.ErrorKindNotFound
	case "RESOURCE_EXHAUSTED":
		kind = core.ErrorKindRateLimited
	case "UNAVAILABLE":
		kind = core.ErrorKindOverloaded
	case "DEADLINE_EXCEEDED":
		kind = core.ErrorKindTimeout
	case "INTERNAL":
		kind = core.ErrorKindUpstream
	}
	if kind != core.ErrorKindInvalidRequest {
		return kind
	}
	msg := strings.ToLower(we.Message)
	switch {
	case strings.Contains(msg, "api key not valid") || strings.Contains(msg, "api_key_invalid") || detailReason(we.Details) == "API_KEY_INVALID":
		return core.ErrorKindAuthentication
	case strings.Contains(msg, "too long") || strings.Contains(msg, "exceeds the maximum number of tokens") ||
		strings.Contains(msg, "token count") && strings.Contains(msg, "exceed"):
		return core.ErrorKindContextLength
	}
	return kind
}

func detailReason(details []json.RawMessage) string {
	for _, raw := range details {
		var d struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(raw, &d) == nil && d.Reason != "" {
			return d.Reason
		}
	}
	return ""
}

// retryDelay reads the RetryInfo detail of an error ("retryDelay": "7s").
func retryDelay(details []json.RawMessage) (time.Duration, bool) {
	for _, raw := range details {
		var d struct {
			RetryDelay string `json:"retryDelay"`
		}
		if json.Unmarshal(raw, &d) != nil || d.RetryDelay == "" {
			continue
		}
		if dur, err := time.ParseDuration(d.RetryDelay); err == nil && dur > 0 {
			return dur, true
		}
	}
	return 0, false
}
