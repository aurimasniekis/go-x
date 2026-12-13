package openaichat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/llm/core"
)

// errorBody is the union of the error shapes OpenAI-compatible servers
// send: {"error": {"message", "type", "code"}}, {"error": "text"} and the
// flat {"message", "type", "code"} of vLLM.
type errorBody struct {
	Error   json.RawMessage `json:"error"`
	Message string          `json:"message"`
	Type    string          `json:"type"`
	Code    json.RawMessage `json:"code"`
}

type errorDetail struct {
	Message string          `json:"message"`
	Type    string          `json:"type"`
	Code    json.RawMessage `json:"code"`
}

// parseError extracts the message, type and code from an error payload.
// ok is false when the payload carries none of them.
func parseError(data []byte) (msg, typ, code string, ok bool) {
	var b errorBody
	if json.Unmarshal(data, &b) != nil {
		return "", "", "", false
	}
	msg, typ, code = b.Message, b.Type, scalar(b.Code)
	if len(b.Error) > 0 {
		var d errorDetail
		var s string
		switch {
		case json.Unmarshal(b.Error, &d) == nil && (d.Message != "" || d.Type != "" || len(d.Code) > 0):
			msg, typ, code = d.Message, d.Type, scalar(d.Code)
		case json.Unmarshal(b.Error, &s) == nil && s != "":
			msg = s
		}
	}
	return msg, typ, code, msg != "" || typ != "" || code != ""
}

// scalar renders a JSON string or number as text.
func scalar(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// classify refines the kind for a status with the provider's own error
// type, code and message. status is zero for errors sent inside a 200
// stream.
func classify(status int, typ, code, msg string) core.ErrorKind {
	kind := core.ErrorKindUpstream
	if status != 0 {
		kind = core.KindForStatus(status)
	}
	if n, err := strconv.Atoi(code); status == 0 && err == nil && n >= 400 && n <= 599 {
		kind = core.KindForStatus(n) // a numeric code is an HTTP status
	}
	tag := strings.ToLower(typ + " " + code)
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(tag, "insufficient_quota"), strings.Contains(tag, "billing"),
		strings.Contains(low, "exceeded your current quota"), strings.Contains(low, "insufficient balance"),
		strings.Contains(low, "insufficient credits"):
		return core.ErrorKindQuotaExhausted
	case strings.Contains(tag, "content_filter"), strings.Contains(tag, "content_policy"):
		return core.ErrorKindContentFilter
	case kind == core.ErrorKindInvalidRequest || status == 0 || status == http.StatusRequestEntityTooLarge:
		if strings.Contains(tag, "context_length") || strings.Contains(low, "context length") ||
			strings.Contains(low, "context_length") || strings.Contains(low, "prompt is too long") ||
			strings.Contains(low, "maximum context") || strings.Contains(low, "too many tokens") {
			return core.ErrorKindContextLength
		}
		if status == 0 {
			if strings.Contains(tag, "rate_limit") {
				return core.ErrorKindRateLimited
			}
			if strings.Contains(tag, "invalid_request") {
				return core.ErrorKindInvalidRequest
			}
		}
	}
	return kind
}

// statusError builds the error for a non-2xx response. The caller closes
// the body.
func (c *Client) statusError(resp *http.Response, key string) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	msg, typ, code, ok := parseError(data)
	if !ok {
		msg = strings.TrimSpace(string(data))
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	e := &core.Error{
		Kind:     classify(resp.StatusCode, typ, code, msg),
		Provider: c.Name(), Status: resp.StatusCode,
		Type:    firstNonEmpty(typ, code),
		Message: c.message(msg, key),
	}
	if d, ok := core.ParseRetryAfter(resp.Header.Get("Retry-After"), c.now()); ok {
		e.RetryAfter = d
	}
	return e
}

// bodyError builds the error for an error payload that arrived inside a
// successful response (an SSE chunk or a 200 JSON body). The request was
// accepted, so it is marked executed.
func (c *Client) bodyError(data []byte, key string) *core.Error {
	msg, typ, code, _ := parseError(data)
	if msg == "" {
		msg = "the server reported an error"
	}
	return &core.Error{
		Kind: classify(0, typ, code, msg), Provider: c.Name(),
		Type: firstNonEmpty(typ, code), Message: c.message(msg, key), Executed: true,
	}
}

func (c *Client) message(msg, key string) string {
	msg = core.Scrub(msg, key)
	if len(msg) > maxMessageLen {
		cut := maxMessageLen
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut] + "..."
	}
	return msg
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// transportError classifies a failure of the HTTP round trip or of reading
// the body. Only failures to connect leave the request provably unexecuted.
func (c *Client) transportError(ctx context.Context, err error, key string) *core.Error {
	e := &core.Error{Provider: c.Name(), Executed: true}
	var dns *net.DNSError
	var op *net.OpError
	switch {
	case ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		e.Kind = core.ErrorKindTimeout
	case ctx.Err() != nil:
		e.Kind = core.ErrorKindCanceled
	case errors.Is(err, context.DeadlineExceeded):
		e.Kind = core.ErrorKindTimeout
	case errors.Is(err, context.Canceled):
		e.Kind = core.ErrorKindCanceled
	default:
		e.Kind = core.ErrorKindNetwork
		var timeout interface{ Timeout() bool }
		if errors.As(err, &timeout) && timeout.Timeout() {
			e.Kind = core.ErrorKindTimeout
		}
		if errors.As(err, &dns) || (errors.As(err, &op) && op.Op == "dial") {
			e.Executed = false
		}
	}
	if key != "" && strings.Contains(err.Error(), key) {
		err = textError(core.Scrub(err.Error(), key))
	}
	e.Err = err
	return e
}

// rateLimits parses the x-ratelimit-* headers OpenAI-style servers send,
// or nil when there are none.
func (c *Client) rateLimits(h http.Header) *core.RateLimits {
	var rl core.RateLimits
	found := false
	num := func(name string) *int64 {
		v := h.Get(name)
		if v == "" {
			return nil
		}
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return nil
		}
		found = true
		return &n
	}
	reset := func(name string) *time.Time {
		v := strings.TrimSpace(h.Get(name))
		if v == "" {
			return nil
		}
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return nil
		}
		found = true
		t := c.now().Add(d)
		return &t
	}
	rl.RequestsLimit = num("X-Ratelimit-Limit-Requests")
	rl.RequestsRemaining = num("X-Ratelimit-Remaining-Requests")
	rl.RequestsReset = reset("X-Ratelimit-Reset-Requests")
	rl.TokensLimit = num("X-Ratelimit-Limit-Tokens")
	rl.TokensRemaining = num("X-Ratelimit-Remaining-Tokens")
	rl.TokensReset = reset("X-Ratelimit-Reset-Tokens")
	if !found {
		return nil
	}
	return &rl
}
