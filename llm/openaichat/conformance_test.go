package openaichat_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/openaichat"
)

// finishFor maps the expected stop reason back to a wire finish reason.
func finishFor(stop core.StopReason) string {
	switch stop {
	case core.StopToolUse:
		return "tool_calls"
	case core.StopMaxTokens:
		return "length"
	case core.StopEndTurn, core.StopSequence, core.StopContentFilter, core.StopRefusal,
		core.StopPause, core.StopError, core.StopUnknown:
	}
	return "stop"
}

func usageJSON(u *core.Usage) map[string]any {
	if u == nil {
		return nil
	}
	m := map[string]any{"prompt_tokens": *u.Input, "completion_tokens": *u.Output}
	if u.CacheRead != nil {
		m["prompt_tokens_details"] = map[string]any{"cached_tokens": *u.CacheRead}
	}
	return m
}

// scenarioHandler speaks the Chat Completions wire format for a scenario.
func scenarioHandler(s coretest.Scenario) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+s.APIKey {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		body, _ := io.ReadAll(r.Body) // reading to EOF lets the server notice a client that leaves
		_ = json.Unmarshal(body, &req)
		if f := s.Fail; f != nil {
			if f.RetryAfter > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(int(f.RetryAfter.Seconds())))
			}
			w.WriteHeader(f.Status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": f.Message, "type": "server_error"}})
			return
		}
		if !req.Stream {
			writeJSONReply(w, s)
			return
		}
		writeStreamReply(w, r, s)
	})
}

func writeJSONReply(w http.ResponseWriter, s coretest.Scenario) {
	msg := map[string]any{"role": "assistant", "content": s.Text}
	if tc := s.ToolCall; tc != nil {
		msg["content"] = nil
		msg["tool_calls"] = []any{map[string]any{
			"id": tc.ID, "type": "function",
			"function": map[string]any{"name": tc.Name, "arguments": string(tc.Arguments)},
		}}
	}
	body := map[string]any{
		"id": "chatcmpl-1", "model": "test-model",
		"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finishFor(s.Stop)}},
	}
	if u := usageJSON(s.Usage); u != nil {
		body["usage"] = u
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func writeStreamReply(w http.ResponseWriter, r *http.Request, s coretest.Scenario) {
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	send := func(delta map[string]any, finish any, usage map[string]any) {
		chunk := map[string]any{"id": "chatcmpl-1", "model": "test-model", "object": "chat.completion.chunk"}
		if delta == nil {
			chunk["choices"] = []any{}
		} else {
			chunk["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}
		}
		if usage != nil {
			chunk["usage"] = usage
		}
		data, _ := json.Marshal(chunk)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		if fl != nil {
			fl.Flush()
		}
	}
	switch {
	case s.Stall:
		send(map[string]any{"role": "assistant", "content": "partial"}, nil, nil)
		<-r.Context().Done()
		return
	case s.ToolCall != nil:
		args := string(s.ToolCall.Arguments)
		half := len(args) / 2
		send(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"index": 0, "id": s.ToolCall.ID, "type": "function",
			"function": map[string]any{"name": s.ToolCall.Name, "arguments": ""},
		}}}, nil, nil)
		for _, part := range []string{args[:half], args[half:]} {
			send(map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "function": map[string]any{"arguments": part},
			}}}, nil, nil)
		}
	default:
		half := len(s.Text) / 2
		send(map[string]any{"role": "assistant", "content": s.Text[:half]}, nil, nil)
		send(map[string]any{"content": s.Text[half:]}, nil, nil)
	}
	send(map[string]any{}, finishFor(s.Stop), nil)
	if u := usageJSON(s.Usage); u != nil {
		send(nil, nil, u)
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

func newConformanceProvider(d openaichat.Dialect) coretest.Factory {
	return func(t *testing.T, s coretest.Scenario) core.Provider {
		t.Helper()
		srv := httptest.NewServer(scenarioHandler(s))
		t.Cleanup(srv.Close)
		c, err := openaichat.New(
			openaichat.WithDialect(d), openaichat.WithBaseURL(srv.URL), openaichat.WithAPIKey(s.APIKey),
			openaichat.WithHTTPClient(srv.Client()),
		)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return c
	}
}

func TestConformance(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"openai", "deepseek", "openrouter", "xai", "ollama", "vllm", "lmstudio"} {
		d, ok := openaichat.DialectByName(strings.ToUpper(name))
		if !ok {
			t.Fatalf("DialectByName(%q) not found", name)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			coretest.Conformance(t, newConformanceProvider(d))
		})
	}
}
