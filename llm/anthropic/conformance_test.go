package anthropic_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
)

var errorTypes = map[core.ErrorKind]string{
	core.ErrorKindRateLimited:    "rate_limit_error",
	core.ErrorKindAuthentication: "authentication_error",
	core.ErrorKindOverloaded:     "overloaded_error",
	core.ErrorKindUpstream:       "api_error",
	core.ErrorKindInvalidRequest: "invalid_request_error",
	core.ErrorKindContextLength:  "invalid_request_error",
}

func usageJSON(u core.Usage, out int64) string {
	m := map[string]int64{}
	if u.Input != nil {
		m["input_tokens"] = *u.Input
	}
	if u.CacheRead != nil {
		m["cache_read_input_tokens"] = *u.CacheRead
	}
	if u.CacheWrite != nil {
		m["cache_creation_input_tokens"] = *u.CacheWrite
	}
	if u.Output != nil {
		m["output_tokens"] = out
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// scenarioHandler speaks the Messages wire protocol for a conformance
// scenario.
func scenarioHandler(s coretest.Scenario) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.Unmarshal(raw, &req)
		if f := s.Fail; f != nil {
			if f.RetryAfter > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(int(f.RetryAfter.Seconds())))
			}
			w.WriteHeader(f.Status)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": "error", "error": map[string]string{"type": errorTypes[f.Kind], "message": f.Message},
			})
			return
		}
		usage := core.Usage{}
		if s.Usage != nil {
			usage = *s.Usage
		}

		stop := string(s.Stop)
		switch {
		case req.Stream:
			w.Header().Set("Content-Type", "text/event-stream")
			start := `{"type":"message_start","message":{"id":"msg_1","model":"claude-test","content":[]`
			if s.Usage != nil {
				start += `,"usage":` + usageJSON(usage, 1)
			}
			_, _ = fmt.Fprint(w, sseEvents("message_start", start+"}}"))
			switch {
			case s.Stall:
				_, _ = fmt.Fprint(w, sseEvents(
					"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
					"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}`))
				flush(w)
				<-r.Context().Done()
				return
			case s.ToolCall != nil:
				args := string(s.ToolCall.Arguments)
				_, _ = fmt.Fprint(w, sseEvents(
					"content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":%q,"name":%q,"input":{}}}`, s.ToolCall.ID, s.ToolCall.Name),
					"content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, args[:5]),
					"content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, args[5:]),
					"content_block_stop", `{"type":"content_block_stop","index":0}`))
			default:
				half := len(s.Text) / 2
				_, _ = fmt.Fprint(w, sseEvents(
					"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
					"content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, s.Text[:half]),
					"content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, s.Text[half:]),
					"content_block_stop", `{"type":"content_block_stop","index":0}`))
			}
			delta := `{"type":"message_delta","delta":{"stop_reason":` + strconv.Quote(anthropicStop(stop)) + `,"stop_sequence":null}`
			if s.Usage != nil {
				delta += `,"usage":` + usageJSON(usage, *usage.Output)
			}
			_, _ = fmt.Fprint(w, sseEvents("message_delta", delta+"}", "message_stop", `{"type":"message_stop"}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			var content any
			if s.ToolCall != nil {
				content = []any{map[string]any{"type": "tool_use", "id": s.ToolCall.ID, "name": s.ToolCall.Name, "input": s.ToolCall.Arguments}}
			} else {
				content = []any{map[string]any{"type": "text", "text": s.Text}}
			}
			msg := map[string]any{
				"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-test",
				"content": content, "stop_reason": anthropicStop(stop), "stop_sequence": nil,
			}
			if s.Usage != nil {
				msg["usage"] = json.RawMessage(usageJSON(usage, *usage.Output))
			}
			_ = json.NewEncoder(w).Encode(msg)
		}
	}
}

func anthropicStop(s string) string {
	if s == "stop_sequence" || s == "tool_use" || s == "end_turn" || s == "max_tokens" {
		return s
	}
	return "end_turn"
}

func TestConformance(t *testing.T) {
	t.Parallel()
	coretest.Conformance(t, func(t *testing.T, s coretest.Scenario) core.Provider {
		t.Helper()
		srv := httptest.NewServer(scenarioHandler(s))
		t.Cleanup(srv.Close)
		return anthropic.New(anthropic.WithBaseURL(srv.URL), anthropic.WithHTTPClient(srv.Client()), anthropic.WithAPIKey(s.APIKey))
	})
}
