package openairesponses_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/openairesponses"
)

// recorder is an httptest server that records every request body and lets
// a test choose the reply.
type recorder struct {
	*httptest.Server
	mu     sync.Mutex
	bodies [][]byte
	heads  []http.Header
}

func newRecorder(tb testing.TB, h http.HandlerFunc) *recorder {
	tb.Helper()
	r := &recorder{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body := readBody(req)
		r.mu.Lock()
		r.bodies = append(r.bodies, body)
		r.heads = append(r.heads, req.Header.Clone())
		r.mu.Unlock()
		req.Body = nopBody(body)
		h(w, req)
	}))
	tb.Cleanup(r.Close)
	return r
}

func (r *recorder) body(tb testing.TB, i int) map[string]any {
	tb.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if i >= len(r.bodies) {
		tb.Fatalf("recorded %d requests, want index %d", len(r.bodies), i)
	}
	var m map[string]any
	if err := json.Unmarshal(r.bodies[i], &m); err != nil {
		tb.Fatalf("request body %d is not JSON: %v", i, err)
	}
	return m
}

// conformanceHandler speaks the Responses wire protocol for a Scenario.
func conformanceHandler(s coretest.Scenario) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.Header.Get("Authorization"), "Bearer "+s.APIKey; got != want {
			writeJSON(w, 401, map[string]any{"error": map[string]any{"message": "bad credentials", "type": "invalid_request_error"}})
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.Unmarshal(readBody(r), &req)
		if f := s.Fail; f != nil {
			if f.RetryAfter > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(int(f.RetryAfter.Seconds())))
			}
			code := map[core.ErrorKind]string{
				core.ErrorKindContextLength: "context_length_exceeded",
				core.ErrorKindRateLimited:   "rate_limit_exceeded",
			}[f.Kind]
			writeJSON(w, f.Status, map[string]any{"error": map[string]any{"message": f.Message, "type": "api_error", "code": nilIfEmpty(code)}})
			return
		}
		if !req.Stream {
			writeJSON(w, 200, completedBody(s))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		sw := &sseWriter{w: w}
		sw.send("response.created", map[string]any{"response": map[string]any{"id": "resp_1", "model": "test-model", "status": "in_progress", "output": []any{}}})
		switch {
		case s.Stall:
			sw.send("response.output_item.added", map[string]any{"output_index": 0, "item": map[string]any{"type": "message", "role": "assistant", "content": []any{}}})
			sw.send("response.content_part.added", map[string]any{"output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": ""}})
			sw.send("response.output_text.delta", map[string]any{"output_index": 0, "content_index": 0, "delta": "partial"})
			<-r.Context().Done()
			return
		case s.ToolCall != nil:
			args := string(s.ToolCall.Arguments)
			half := len(args) / 2
			sw.send("response.output_item.added", map[string]any{"output_index": 0, "item": map[string]any{"type": "function_call", "call_id": s.ToolCall.ID, "name": s.ToolCall.Name, "arguments": ""}})
			sw.send("response.function_call_arguments.delta", map[string]any{"output_index": 0, "delta": args[:half]})
			sw.send("response.function_call_arguments.delta", map[string]any{"output_index": 0, "delta": args[half:]})
			sw.send("response.function_call_arguments.done", map[string]any{"output_index": 0, "arguments": args})
			sw.send("response.output_item.done", map[string]any{"output_index": 0, "item": map[string]any{"type": "function_call", "call_id": s.ToolCall.ID, "name": s.ToolCall.Name, "arguments": args}})
		default:
			half := len(s.Text) / 2
			sw.send("response.output_item.added", map[string]any{"output_index": 0, "item": map[string]any{"type": "message", "role": "assistant", "content": []any{}}})
			sw.send("response.content_part.added", map[string]any{"output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": ""}})
			sw.send("response.output_text.delta", map[string]any{"output_index": 0, "content_index": 0, "delta": s.Text[:half]})
			sw.send("response.output_text.delta", map[string]any{"output_index": 0, "content_index": 0, "delta": s.Text[half:]})
			sw.send("response.output_text.done", map[string]any{"output_index": 0, "content_index": 0, "text": s.Text})
			sw.send("response.content_part.done", map[string]any{"output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": s.Text}})
			sw.send("response.output_item.done", map[string]any{"output_index": 0, "item": messageItem(s.Text)})
		}
		sw.send("response.completed", map[string]any{"response": completedBody(s)})
	}
}

func messageItem(text string) map[string]any {
	return map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}}
}

func completedBody(s coretest.Scenario) map[string]any {
	body := map[string]any{"id": "resp_1", "model": "test-model", "status": "completed"}
	if s.ToolCall != nil {
		body["output"] = []any{map[string]any{"type": "function_call", "call_id": s.ToolCall.ID, "name": s.ToolCall.Name, "arguments": string(s.ToolCall.Arguments)}}
	} else {
		body["output"] = []any{messageItem(s.Text)}
	}
	if u := s.Usage; u != nil {
		usage := map[string]any{"input_tokens": *u.Input, "output_tokens": *u.Output}
		if u.CacheRead != nil {
			usage["input_tokens_details"] = map[string]any{"cached_tokens": *u.CacheRead}
		}
		body["usage"] = usage
	}
	return body
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// sseWriter writes server-sent events and flushes each one.
type sseWriter struct{ w http.ResponseWriter }

func (s *sseWriter) send(typ string, fields map[string]any) {
	fields["type"] = typ
	b, _ := json.Marshal(fields)
	_, _ = fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", typ, b)
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}

// rawSSE writes an SSE fixture verbatim and flushes.
func rawSSE(w http.ResponseWriter, fixture string) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprint(w, strings.TrimLeft(fixture, "\n"))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func newProvider(srv *recorder, opts ...openairesponses.Option) *openairesponses.Client {
	return openairesponses.New(append([]openairesponses.Option{openairesponses.WithBaseURL(srv.URL)}, opts...)...)
}
