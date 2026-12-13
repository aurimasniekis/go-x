package gemini_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/gemini"
)

var googleStatus = map[core.ErrorKind]string{
	core.ErrorKindRateLimited:    "RESOURCE_EXHAUSTED",
	core.ErrorKindAuthentication: "UNAUTHENTICATED",
	core.ErrorKindOverloaded:     "UNAVAILABLE",
	core.ErrorKindContextLength:  "INVALID_ARGUMENT",
	core.ErrorKindInvalidRequest: "INVALID_ARGUMENT",
	core.ErrorKindUpstream:       "INTERNAL",
}

func usageJSON(u *core.Usage) map[string]any {
	if u == nil {
		return nil
	}
	m := map[string]any{}
	if u.Input != nil {
		m["promptTokenCount"] = *u.Input
	}
	if u.Output != nil {
		m["candidatesTokenCount"] = *u.Output
	}
	if u.CacheRead != nil {
		m["cachedContentTokenCount"] = *u.CacheRead
	}
	return m
}

// scenarioHandler speaks the Gemini wire format for a conformance scenario.
func scenarioHandler(s coretest.Scenario) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		streaming := strings.Contains(r.URL.Path, ":streamGenerateContent")
		if f := s.Fail; f != nil {
			if f.RetryAfter > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(int(f.RetryAfter.Seconds())))
			}
			body, _ := json.Marshal(map[string]any{"error": map[string]any{
				"code": f.Status, "message": f.Message, "status": googleStatus[f.Kind],
			}})
			writeJSON(w, f.Status, string(body))
			return
		}
		chunk := func(parts []map[string]any, finish string, usage map[string]any) string {
			cand := map[string]any{"content": map[string]any{"role": "model", "parts": parts}}
			if finish != "" {
				cand["finishReason"] = finish
			}
			m := map[string]any{"candidates": []any{cand}, "modelVersion": "test-model", "responseId": "resp_1"}
			if usage != nil {
				m["usageMetadata"] = usage
			}
			b, _ := json.Marshal(m)
			return string(b)
		}
		switch {
		case s.Stall:
			writeSSE(w, "")
			_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk([]map[string]any{{"text": "partial"}}, "", nil))
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
		case s.ToolCall != nil:
			call := map[string]any{"functionCall": map[string]any{
				"id": s.ToolCall.ID, "name": s.ToolCall.Name, "args": s.ToolCall.Arguments,
			}}
			body := chunk([]map[string]any{call}, "STOP", usageJSON(s.Usage))
			if streaming {
				writeSSE(w, "data: "+body+"\n\n")
			} else {
				writeJSON(w, http.StatusOK, body)
			}
		default:
			mid := len(s.Text) / 2
			if streaming {
				writeSSE(w, "data: "+chunk([]map[string]any{{"text": s.Text[:mid]}}, "", nil)+"\n\n"+
					"data: "+chunk([]map[string]any{{"text": s.Text[mid:]}}, "STOP", usageJSON(s.Usage))+"\n\n")
			} else {
				writeJSON(w, http.StatusOK, chunk([]map[string]any{{"text": s.Text}}, "STOP", usageJSON(s.Usage)))
			}
		}
	}
}

func TestConformance(t *testing.T) {
	t.Parallel()
	coretest.Conformance(t, func(t *testing.T, s coretest.Scenario) core.Provider {
		t.Helper()
		a := newAPI(t, scenarioHandler(s))
		return a.client(t, gemini.WithAPIKey(s.APIKey))
	})
}
