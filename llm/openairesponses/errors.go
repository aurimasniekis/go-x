package openairesponses

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
)

// maxMessage bounds an error message taken from a non-JSON body.
const maxMessage = 512

// httpError turns a non-2xx answer into a classified, scrubbed error. The
// server answered, so the request is not marked executed.
func (c *Client) httpError(key string, status int, h http.Header, body []byte) *core.Error {
	var env struct {
		Error  *wireError `json:"error"`
		Detail flexString `json:"detail"`
	}
	var werr wireError
	if json.Unmarshal(body, &env) == nil {
		switch {
		case env.Error != nil:
			werr = *env.Error
		case env.Detail != "":
			werr.Message = env.Detail
		}
	}
	if werr.Message == "" {
		msg := strings.TrimSpace(string(body))
		if len(msg) > maxMessage {
			msg = strings.ToValidUTF8(msg[:maxMessage], "") + "..."
		}
		werr.Message = flexString(msg)
	}
	e := &core.Error{
		Kind:     refineKind(core.KindForStatus(status), werr),
		Provider: c.name,
		Status:   status,
		Type:     core.Scrub(cmpOr(string(werr.Code), string(werr.Type)), key),
		Message:  core.Scrub(string(werr.Message), key),
	}
	if d, ok := core.ParseRetryAfter(h.Get("Retry-After"), c.now()); ok {
		e.RetryAfter = d
	} else if ms, err := strconv.ParseInt(h.Get("Retry-After-Ms"), 10, 64); err == nil && ms > 0 && ms < 1e9 {
		e.RetryAfter = time.Duration(ms) * time.Millisecond
	}
	return e
}

// refineKind sharpens a status-derived kind with the API's error code.
func refineKind(kind core.ErrorKind, w wireError) core.ErrorKind {
	code := strings.ToLower(string(w.Code))
	typ := strings.ToLower(string(w.Type))
	msg := strings.ToLower(string(w.Message))
	switch {
	case code == "context_length_exceeded" || strings.Contains(msg, "context length") ||
		strings.Contains(msg, "context window") || strings.Contains(msg, "prompt is too long"):
		return core.ErrorKindContextLength
	case code == "insufficient_quota" || typ == "insufficient_quota":
		return core.ErrorKindQuotaExhausted
	case code == "rate_limit_exceeded" || typ == "rate_limit_exceeded":
		return core.ErrorKindRateLimited
	case code == "model_not_found":
		return core.ErrorKindNotFound
	case code == "content_policy_violation" || code == "content_filter" || code == "invalid_prompt":
		return core.ErrorKindContentFilter
	}
	return kind
}

// failedError converts the error object of a failed response or of an
// in-stream "error" event. The request was being processed, so Executed
// is set.
func (c *Client) failedError(key string, w *wireError) *core.Error {
	var werr wireError
	if w != nil {
		werr = *w
	}
	kind := refineKind(core.ErrorKindUpstream, werr)
	if kind == core.ErrorKindUpstream {
		switch strings.ToLower(string(werr.Code)) {
		case "invalid_image", "invalid_image_format", "invalid_base64_image", "image_parse_error", "empty_image_file":
			kind = core.ErrorKindInvalidRequest
		}
	}
	msg := string(werr.Message)
	if msg == "" {
		msg = "response failed"
	}
	return &core.Error{
		Kind: kind, Provider: c.name, Executed: true,
		Type: core.Scrub(cmpOr(string(werr.Code), string(werr.Type)), key), Message: core.Scrub(msg, key),
	}
}
