package deepgram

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

// readLimit bounds one WebSocket message from the server.
const readLimit = 1 << 20

// maxResponse bounds a batch response body.
const maxResponse = 32 << 20

// classify maps a failure onto the speech error vocabulary. status is the
// HTTP status (0 inside an open stream). The vendor code wins, then the HTTP
// status; the words of the message are only a fallback when neither says
// anything.
func classify(status int, code, msg string) error {
	if err := byWords(strings.ToLower(code)); err != nil {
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
	case has("net-0001", "did not receive audio", "did not receive a keep"):
		return speech.ErrSessionEnded
	case has("insufficient_credits", "credit", "balance", "quota"):
		return speech.ErrQuotaExceeded
	case has("invalid_auth", "insufficient_permissions", "forbidden", "unauthorized", "invalid credentials",
		"api key", "authentication"):
		return speech.ErrUnauthorized
	case has("too_many_requests", "too many", "rate limit", "rate_limit", "concurrent", "throttl"):
		return speech.ErrRateLimited
	case has("bad_request", "data-0000", "invalid_query", "invalid_audio", "unsupported", "invalid request",
		"could not process", "payload cannot be decoded"):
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
	code, msg := parseError(b)
	if msg == "" {
		msg = strings.TrimSpace(string(b))
		if len(msg) > 200 {
			msg = msg[:200]
		}
	}
	return c.providerErr(resp.StatusCode, code, msg)
}

// parseError extracts the code and message from a Deepgram error body:
// {"err_code","err_msg"} (the API), {"error","reason"} or
// {"code","message"}.
func parseError(b []byte) (code, msg string) {
	var body struct {
		ErrCode     string `json:"err_code"`
		ErrMsg      string `json:"err_msg"`
		Code        string `json:"code"`
		Variant     string `json:"variant"`
		Error       string `json:"error"`
		Reason      string `json:"reason"`
		Message     string `json:"message"`
		Description string `json:"description"`
	}
	if json.Unmarshal(b, &body) != nil {
		return "", ""
	}
	code = firstOf(body.ErrCode, body.Code, body.Variant, body.Error)
	msg = firstOf(body.ErrMsg, body.Message, body.Description, body.Reason)
	if msg == "" && body.Error != "" && code != body.Error {
		msg = body.Error
	}
	return code, msg
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// connectErr turns a failed WebSocket handshake into an error.
func (c *config) connectErr(ctx interface{ Err() error }, resp *http.Response, err error) error {
	if e := ctx.Err(); e != nil {
		return fmt.Errorf("deepgram: connect: %w", e)
	}
	if resp != nil && resp.StatusCode >= 300 {
		return fmt.Errorf("deepgram: connect: %w", c.httpError(resp))
	}
	pe := c.providerErr(0, "", c.scrubErr(err).Error())
	pe.Err = speech.ErrUnavailable
	return fmt.Errorf("deepgram: connect: %w", pe)
}

// closeSentinel refines the class of a close code: the vendor's own words
// (cur) win for authorization and session ends, the code decides otherwise.
func closeSentinel(code websocket.StatusCode, cur error) error {
	switch {
	case code == websocket.StatusTryAgainLater:
		return speech.ErrRateLimited
	case code == websocket.StatusPolicyViolation || code == websocket.StatusUnsupportedData || code == websocket.StatusInvalidFramePayloadData:
		if errors.Is(cur, speech.ErrUnauthorized) {
			return cur
		}
		return speech.ErrInvalidRequest
	case code == websocket.StatusInternalError && !errors.Is(cur, speech.ErrSessionEnded):
		return speech.ErrUnavailable
	}
	return cur
}

// closeErr turns a WebSocket read error on a live connection into an error
// for the stream's consumer.
func (c *config) closeErr(err error) error {
	if ce, ok := errors.AsType[websocket.CloseError](err); ok {
		pe := c.providerErr(0, strconv.Itoa(int(ce.Code)), ce.Reason)
		pe.Err = closeSentinel(ce.Code, pe.Err)
		return pe
	}
	pe := c.providerErr(0, "", c.scrubErr(err).Error())
	pe.Err = speech.ErrUnavailable
	return fmt.Errorf("deepgram: connection lost: %w", pe)
}
