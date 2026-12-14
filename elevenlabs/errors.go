package elevenlabs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/speech"
)

// classify maps an ElevenLabs failure to a sentinel of package speech. code
// is the vendor's error code or status string, msg its message and status the
// HTTP status (0 inside an open stream). The vendor code wins, then the HTTP
// status; the words of the message are only a fallback when neither says
// anything, because a message may mention credits or keys for any reason.
func classify(status int, code, msg string) error {
	code = strings.ToLower(code)
	if err := byWords(code); err != nil {
		return err
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return speech.ErrUnauthorized
	case status == http.StatusPaymentRequired:
		return speech.ErrQuotaExceeded
	case status == http.StatusTooManyRequests:
		return speech.ErrRateLimited
	case status >= 500:
		return speech.ErrUnavailable
	case status >= 400:
		return speech.ErrInvalidRequest
	}
	if err := byWords(strings.ToLower(msg)); err != nil {
		return err
	}
	return speech.ErrUnavailable
}

// byWords maps known vendor codes and phrases in text to a sentinel, or nil.
func byWords(text string) error {
	has := func(subs ...string) bool {
		for _, s := range subs {
			if strings.Contains(text, s) {
				return true
			}
		}
		return false
	}
	switch {
	case has("session_time_limit", "insufficient_audio_activity"):
		return speech.ErrSessionEnded
	case has("quota", "credits"):
		return speech.ErrQuotaExceeded
	case has("invalid_api_key", "needs_authorization", "unauthorized", "auth_error", "unaccepted_terms",
		"api key", "authentication"):
		return speech.ErrUnauthorized
	case has("rate_limit", "rate limit", "too_many", "too many", "concurrent", "system_busy", "resource_exhausted",
		"queue_overflow", "commit_throttled", "throttl", "try again"):
		return speech.ErrRateLimited
	case has("input_error", "chunk_size", "invalid_request", "bad_request", "invalid request", "validation"):
		return speech.ErrInvalidRequest
	}
	return nil
}

// providerErr builds the error for a vendor failure.
func (c *config) providerErr(status int, code, msg string) *speech.ProviderError {
	return &speech.ProviderError{
		Provider: Name,
		Code:     code,
		Message:  c.scrub(msg),
		Status:   status,
		Err:      classify(status, code, msg),
	}
}

// httpError turns a failed HTTP response (or handshake) into an error. It
// reads at most 64 KiB of the body and closes it.
func (c *config) httpError(resp *http.Response) error {
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	code, msg := parseDetail(b)
	if msg == "" {
		msg = strings.TrimSpace(string(b))
		if len(msg) > 200 {
			msg = msg[:200]
		}
	}
	return c.providerErr(resp.StatusCode, code, msg)
}

// parseDetail extracts the status code and message from an ElevenLabs error
// body: {"detail": {"status","message"}}, {"detail": "text"} or
// {"detail": [{"msg"}]}.
func parseDetail(b []byte) (code, msg string) {
	var body struct {
		Detail  json.RawMessage `json:"detail"`
		Message string          `json:"message"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(b, &body) != nil {
		return "", ""
	}
	if body.Message != "" {
		msg = body.Message
	}
	if len(body.Detail) > 0 {
		var obj struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		}
		var str string
		var list []struct {
			Msg string `json:"msg"`
		}
		switch {
		case json.Unmarshal(body.Detail, &obj) == nil:
			code, msg = obj.Status, obj.Message
		case json.Unmarshal(body.Detail, &str) == nil:
			msg = str
		case json.Unmarshal(body.Detail, &list) == nil && len(list) > 0:
			msg = list[0].Msg
			code = "validation_error"
		}
	}
	if msg == "" {
		msg, _ = messageOf(body.Error)
	}
	return code, msg
}

// messageOf reads a string or an object with a message from raw.
func messageOf(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	var o struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &o) == nil && o.Message != "" {
		return o.Message, true
	}
	return string(raw), true
}

// connectErr turns a failed WebSocket handshake into an error.
func (c *config) connectErr(ctx interface{ Err() error }, resp *http.Response, err error) error {
	if e := ctx.Err(); e != nil {
		return fmt.Errorf("elevenlabs: connect: %w", e)
	}
	if resp != nil && resp.StatusCode >= 300 {
		return fmt.Errorf("elevenlabs: connect: %w", c.httpError(resp))
	}
	pe := c.providerErr(0, "", c.scrubErr(err).Error())
	pe.Err = speech.ErrUnavailable
	return fmt.Errorf("elevenlabs: connect: %w", pe)
}

// closeErr turns a WebSocket read error on a live connection into an error
// for the stream's consumer.
func (c *config) closeErr(err error) error {
	if ce, ok := errors.AsType[websocket.CloseError](err); ok {
		pe := c.providerErr(0, strconv.Itoa(int(ce.Code)), ce.Reason)
		if ce.Code == websocket.StatusTryAgainLater {
			pe.Err = speech.ErrRateLimited
		}
		return pe
	}
	pe := c.providerErr(0, "", c.scrubErr(err).Error())
	pe.Err = speech.ErrUnavailable
	return fmt.Errorf("elevenlabs: connection lost: %w", pe)
}
