package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/aurimasniekis/go-x/llm/core"
)

// errorBody is the JSON the API sends with a failure, also inside an
// "error" stream event.
type errorBody struct {
	Type  string `json:"type"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// statusError classifies a non-2xx response. A response the server sent
// means it did not process the request, so Executed is false.
func (c *Client) statusError(resp *http.Response, body []byte, key string) *core.Error {
	var eb errorBody
	msg := ""
	if json.Unmarshal(body, &eb) == nil && (eb.Error.Type != "" || eb.Error.Message != "") {
		msg = eb.Error.Message
	} else {
		eb = errorBody{}
		msg = strings.TrimSpace(string(body))
		if len(msg) > 512 {
			msg = msg[:512] + "..."
		}
	}
	e := &core.Error{
		Kind:     kindFor(resp.StatusCode, eb.Error.Type, msg),
		Provider: c.name,
		Status:   resp.StatusCode,
		Type:     eb.Error.Type,
		Message:  core.Scrub(msg, key),
	}
	if d, ok := core.ParseRetryAfter(resp.Header.Get("Retry-After"), c.clk.Now()); ok {
		e.RetryAfter = d
	}
	return e
}

// kindFor refines the status-based kind with the API's own error type.
func kindFor(status int, typ, msg string) core.ErrorKind {
	k := core.KindForStatus(status)
	switch typ {
	case "rate_limit_error":
		return core.ErrorKindRateLimited
	case "overloaded_error":
		return core.ErrorKindOverloaded
	case "authentication_error":
		return core.ErrorKindAuthentication
	case "permission_error":
		return core.ErrorKindPermission
	case "not_found_error":
		return core.ErrorKindNotFound
	case "billing_error":
		return core.ErrorKindQuotaExhausted
	case "timeout_error":
		return core.ErrorKindTimeout
	case "request_too_large":
		return core.ErrorKindContextLength
	case "invalid_request_error":
		if status == http.StatusBadRequest && isContextLength(msg) {
			return core.ErrorKindContextLength
		}
	}
	if k == core.ErrorKindInvalidRequest && status == http.StatusBadRequest && isContextLength(msg) {
		return core.ErrorKindContextLength
	}
	return k
}

func isContextLength(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "prompt is too long") ||
		strings.Contains(m, "exceed context limit") ||
		strings.Contains(m, "exceeds the context window") ||
		strings.Contains(m, "maximum context length")
}

// streamEventError converts an "error" stream event. The HTTP status was
// 200, so the request ran: Executed is true.
func (c *Client) streamEventError(data []byte, key string) *core.Error {
	var eb errorBody
	_ = json.Unmarshal(data, &eb)
	msg := eb.Error.Message
	if msg == "" {
		msg = "error event without a message"
	}
	k := kindFor(0, eb.Error.Type, msg)
	if k == core.ErrorKindProtocol || k == core.ErrorKindInvalidRequest && eb.Error.Type == "" {
		k = core.ErrorKindUpstream
	}
	if eb.Error.Type == "api_error" {
		k = core.ErrorKindUpstream
	}
	return &core.Error{
		Kind: k, Provider: c.name, Type: eb.Error.Type, Message: core.Scrub(msg, key), Executed: true,
	}
}

// transportError classifies a failure of the HTTP round trip. It is marked
// Executed unless the connection was never established, because after
// that the server may have processed the request.
func (c *Client) transportError(ctx context.Context, err error, key string) *core.Error {
	e := &core.Error{Provider: c.name, Err: scrubbedError(core.Scrub(err.Error(), key)), Executed: !neverSent(err)}
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		e.Kind = core.ErrorKindCanceled
		e.Err = context.Canceled
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		e.Kind = core.ErrorKindTimeout
		e.Err = context.DeadlineExceeded
	default:
		e.Kind = core.ErrorKindNetwork
	}
	return e
}

// scrubbedError carries the text of a transport error with the key removed.
type scrubbedError string

func (e scrubbedError) Error() string { return string(e) }

// neverSent reports whether err means no request bytes reached a server:
// a failed name lookup or connection attempt.
func neverSent(err error) bool {
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}
