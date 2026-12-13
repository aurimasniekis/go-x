package openairesponses_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/openairesponses"
)

func TestGenerateReasoningAndCalls(t *testing.T) {
	t.Parallel()
	body := fixture(t, "response_reasoning_tools.json")
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("x-ratelimit-limit-requests", "500")
		w.Header().Set("x-ratelimit-remaining-tokens", "1000")
		w.Header().Set("x-ratelimit-reset-tokens", "6m0s")
		_, _ = w.Write([]byte(body))
	})
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	p := newProvider(srv, openairesponses.WithClock(func() time.Time { return now }))
	resp, err := p.Generate(t.Context(), request("go"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.ID != "resp_r1" || resp.Model != "model-2026-01-01" || resp.Stop != core.StopToolUse {
		t.Errorf("resp = %q %q %q", resp.ID, resp.Model, resp.Stop)
	}
	if resp.Text() != "Let me look." || len(resp.ToolCalls()) != 2 {
		t.Errorf("text %q, %d calls", resp.Text(), len(resp.ToolCalls()))
	}
	var sealed *core.Sealed
	for _, p := range resp.Parts {
		if p.Kind == core.PartSealed {
			sealed = p.Sealed
		}
	}
	if sealed == nil || !strings.Contains(sealed.Data, "enc_abc==") {
		t.Errorf("sealed = %+v, want the encrypted reasoning item", sealed)
	}
	var raw map[string]any
	if err := json.Unmarshal(resp.Raw, &raw); err != nil || raw["future_field"] == nil {
		t.Errorf("Raw = %s, want the whole body including fields the package does not model", resp.Raw)
	}
	rl := resp.RateLimits
	if rl == nil || *rl.RequestsLimit != 500 || *rl.TokensRemaining != 1000 || !rl.TokensReset.Equal(now.Add(6*time.Minute)) || rl.RequestsReset != nil {
		t.Errorf("rate limits = %+v", rl)
	}
	if *resp.Usage.Reasoning != 30 {
		t.Errorf("reasoning tokens = %v", resp.Usage.Reasoning)
	}
}

func TestGenerateStatuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
		stop core.StopReason
		kind core.ErrorKind
	}{
		{"max_tokens", `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}`, core.StopMaxTokens, ""},
		{"content_filter", `{"status":"incomplete","incomplete_details":{"reason":"content_filter"},"output":[]}`, core.StopContentFilter, ""},
		{"incomplete_other", `{"status":"incomplete","incomplete_details":{"reason":"x"},"output":[]}`, core.StopUnknown, ""},
		{"refusal", `{"status":"completed","output":[{"type":"message","content":[{"type":"refusal","refusal":"no"}]}]}`, core.StopRefusal, ""},
		{"failed_server", `{"status":"failed","error":{"code":"server_error","message":"boom"}}`, "", core.ErrorKindUpstream},
		{"failed_context", `{"status":"failed","error":{"code":"context_length_exceeded","message":"too long"}}`, "", core.ErrorKindContextLength},
		{"failed_image", `{"status":"failed","error":{"code":"invalid_image","message":"bad image"}}`, "", core.ErrorKindInvalidRequest},
		{"failed_numeric_code", `{"status":"failed","error":{"code":503,"message":"x"}}`, "", core.ErrorKindUpstream},
		{"queued", `{"status":"queued"}`, "", core.ErrorKindProtocol},
		{"not_json", `<html>`, "", core.ErrorKindProtocol},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tt.body)) })
			resp, err := newProvider(srv).Generate(t.Context(), request("x"))
			if tt.kind != "" {
				var ce *core.Error
				if !errors.As(err, &ce) || ce.Kind != tt.kind || !ce.Executed {
					t.Errorf("error = %v, want kind %q with Executed", err, tt.kind)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if resp.Stop != tt.stop {
				t.Errorf("stop = %q, want %q", resp.Stop, tt.stop)
			}
		})
	}
}

func TestGenerateRejectsLossesUnlessAllowed(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"completed","output":[]}`))
	})
	p := newProvider(srv)
	req := request("x")
	req.Stop = []string{"END"}
	_, err := p.Generate(t.Context(), req)
	var le *core.LossError
	if !errors.As(err, &le) || !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("error = %v, want a *core.LossError", err)
	}
	if len(srv.bodies) != 0 {
		t.Error("a rejected request must not be sent")
	}
	req.AllowLosses = true
	resp, err := p.Generate(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Losses) != 1 || resp.Losses[0].Feature != "stop" {
		t.Errorf("losses = %+v, want the dropped stop sequences", resp.Losses)
	}
	if _, ok := srv.body(t, 0)["stop"]; ok {
		t.Error("stop sequences were sent")
	}
}

func TestHTTPErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		status  int
		body    string
		headers map[string]string
		kind    core.ErrorKind
		typ     string
		retry   time.Duration
	}{
		{"quota", 429, `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota"}}`, nil, core.ErrorKindQuotaExhausted, "insufficient_quota", 0},
		{"rate_retry_ms", 429, `{"error":{"message":"x","code":"rate_limit_exceeded"}}`, map[string]string{"Retry-After-Ms": "1500"}, core.ErrorKindRateLimited, "rate_limit_exceeded", 1500 * time.Millisecond},
		{"rate_http_date", 429, `{"error":{"message":"x"}}`, map[string]string{"Retry-After": "Sun, 13 Dec 2026 12:00:30 GMT"}, core.ErrorKindRateLimited, "", 30 * time.Second},
		{"context_by_message", 400, `{"error":{"message":"This model's maximum context length is 8192 tokens","type":"invalid_request_error"}}`, nil, core.ErrorKindContextLength, "invalid_request_error", 0},
		{"model_not_found", 404, `{"error":{"message":"no such model","code":"model_not_found"}}`, nil, core.ErrorKindNotFound, "model_not_found", 0},
		{"detail_body", 403, `{"detail":"forbidden here"}`, nil, core.ErrorKindPermission, "", 0},
		{"plain_text", 502, "Bad gateway", nil, core.ErrorKindUpstream, "", 0},
		{"content_filter", 400, `{"error":{"message":"flagged","code":"invalid_prompt"}}`, nil, core.ErrorKindContentFilter, "invalid_prompt", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tt.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			})
			now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
			p := newProvider(srv, openairesponses.WithClock(func() time.Time { return now }))
			_, err := p.Generate(t.Context(), request("x"))
			var ce *core.Error
			if !errors.As(err, &ce) {
				t.Fatalf("error = %v", err)
			}
			if ce.Kind != tt.kind || ce.Status != tt.status || ce.Type != tt.typ || ce.RetryAfter != tt.retry || ce.Message == "" {
				t.Errorf("error = %+v, want kind %q type %q retry %v", ce, tt.kind, tt.typ, tt.retry)
			}
		})
	}
}

func TestPlainTextErrorBodyIsTruncated(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(strings.Repeat("x", 5000)))
	})
	_, err := newProvider(srv).Generate(t.Context(), request("x"))
	var ce *core.Error
	if !errors.As(err, &ce) || len(ce.Message) > 600 {
		t.Errorf("message length = %d, want it cut to about 512", len(ce.Message))
	}
}

func TestTransportErrors(t *testing.T) {
	t.Parallel()
	t.Run("dial_not_executed", func(t *testing.T) {
		t.Parallel()
		srv := newRecorder(t, func(http.ResponseWriter, *http.Request) {})
		url := srv.URL
		srv.Close()
		_, err := openairesponses.New(openairesponses.WithBaseURL(url)).Generate(t.Context(), request("x"))
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Kind != core.ErrorKindNetwork || ce.Executed {
			t.Errorf("error = %v, want network and not executed", err)
		}
		if !ce.Retryable() {
			t.Error("a failed dial should be Retryable")
		}
	})
	t.Run("deadline_is_ambiguous", func(t *testing.T) {
		t.Parallel()
		srv := newRecorder(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := newProvider(srv).Generate(ctx, request("x"))
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Kind != core.ErrorKindTimeout || !ce.Executed || ce.Retryable() {
			t.Errorf("error = %v, want timeout with Executed", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Error("the underlying context error is lost")
		}
	})
	t.Run("body_cut", func(t *testing.T) {
		t.Parallel()
		srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("{"))
		})
		_, err := newProvider(srv).Generate(t.Context(), request("x"))
		var ce *core.Error
		if !errors.As(err, &ce) || !ce.Executed {
			t.Errorf("error = %v, want an Executed failure", err)
		}
	})
}
