package openaistt

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/aurimasniekis/go-x/speech"
)

// classify maps a failure to a sentinel of package speech. code is the
// vendor's error code or type and msg its message. OpenAI reports exhausted
// credit as a 429 with the code insufficient_quota, so the vendor code wins
// over the HTTP status.
func classify(status int, code string) error {
	code = strings.ToLower(code)
	switch {
	case has(code, "insufficient_quota", "billing", "quota_exceeded"):
		return speech.ErrQuotaExceeded
	case has(code, "invalid_api_key", "authentication", "permission", "unauthorized"):
		return speech.ErrUnauthorized
	case has(code, "rate_limit", "too_many", "overloaded", "server_error"):
		if status >= 500 {
			return speech.ErrUnavailable
		}
		return speech.ErrRateLimited
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return speech.ErrUnauthorized
	case status == http.StatusPaymentRequired:
		return speech.ErrQuotaExceeded
	case status == http.StatusTooManyRequests:
		return speech.ErrRateLimited
	case status == http.StatusRequestTimeout, status >= 500:
		return speech.ErrUnavailable
	case status >= 400:
		return speech.ErrInvalidRequest
	}
	return speech.ErrUnavailable // an unexpected 1xx, 2xx or 3xx
}

func has(text string, subs ...string) bool {
	for _, s := range subs {
		if strings.Contains(text, s) {
			return true
		}
	}
	return false
}

// providerErr builds the error for a vendor failure.
func (c *config) providerErr(status int, code, msg string) *speech.ProviderError {
	return &speech.ProviderError{
		Provider: c.name,
		Code:     code,
		Message:  c.scrub(msg),
		Status:   status,
		Err:      classify(status, code),
	}
}

// httpError turns a failed HTTP response into an error. It reads at most
// 64 KiB of the body and closes it.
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
	if resp.StatusCode < 400 {
		msg = "unexpected status; redirects are not followed"
	}
	return c.providerErr(resp.StatusCode, code, msg)
}

// parseError extracts the code and message from an error body:
// {"error": {"message","type","code"}} (OpenAI, Groq), {"error": "text"}
// (whisper.cpp) or {"message": "text"}.
func parseError(b []byte) (code, msg string) {
	var body struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(b, &body) != nil {
		return "", ""
	}
	msg = body.Message
	if len(body.Error) == 0 {
		return "", msg
	}
	var obj struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	}
	var str string
	switch {
	case json.Unmarshal(body.Error, &obj) == nil:
		if s, ok := obj.Code.(string); ok && s != "" {
			code = s
		} else {
			code = obj.Type
		}
		if obj.Message != "" {
			msg = obj.Message
		}
	case json.Unmarshal(body.Error, &str) == nil:
		msg = str
	}
	return code, msg
}
