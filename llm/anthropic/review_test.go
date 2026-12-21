package anthropic_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
)

// A server that accepts the connection but never sends headers must be cut
// off by the idle timeout, not hang the stream.
func TestStreamIdleTimeoutBeforeHeaders(t *testing.T) {
	t.Parallel()
	fake := clock.NewFake(time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC))
	// The handler reports that the request arrived and then blocks until the
	// client goes away or the test ends, so cleanup can never hang on it.
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	_, opts := serve(t, func(_ http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	t.Cleanup(func() { close(release) }) // runs before the server's Close
	c := anthropic.New(append(opts, anthropic.WithClock(fake), anthropic.WithIdleTimeout(time.Minute))...)
	done := make(chan error, 1)
	go func() {
		for _, err := range c.Stream(t.Context(), userReq("x")) {
			done <- err
			return
		}
		done <- nil
	}()
	// Fire the timeout only once the server holds the request, so the
	// cancellation always hits an in-flight request.
	select {
	case <-arrived:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if err := fake.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Minute)
	err := <-done
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Kind != core.ErrorKindTimeout || !ce.Executed {
		t.Errorf("error = %v, want an idle timeout with Executed set", err)
	}
}

func TestStreamErrorEventInvalidRequest(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	_, opts := serve(t, sseReply(rec, sseEvents(
		"message_start", `{"type":"message_start","message":{"id":"m"}}`,
		"error", `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`)))
	_, _, err := collect(t, anthropic.New(opts...), userReq("x"))
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Kind != core.ErrorKindInvalidRequest || !ce.Executed {
		t.Errorf("error = %v, want invalid_request with Executed set", err)
	}
}

func TestToolIDsStayUnique(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	_, opts := serve(t, jsonReply(rec, okMessage))
	req := &core.Request{Model: "m", Messages: []core.Message{
		core.User("go"),
		{Role: core.RoleAssistant, Parts: []core.Part{
			core.ToolCallPart("a.b", "f", nil), core.ToolCallPart("a_b", "f", nil),
		}},
		{Role: core.RoleTool, Parts: []core.Part{
			core.ToolResultText("a.b", "one", false), core.ToolResultText("a_b", "two", false),
		}},
	}}
	if _, err := anthropic.New(opts...).Generate(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	body, _ := rec.last(t)
	var got struct {
		Messages []struct {
			Content []struct {
				Type      string `json:"type"`
				ID        string `json:"id"`
				ToolUseID string `json:"tool_use_id"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	var calls, results []string
	for _, m := range got.Messages {
		for _, b := range m.Content {
			switch b.Type {
			case "tool_use":
				calls = append(calls, b.ID)
			case "tool_result":
				results = append(results, b.ToolUseID)
			}
		}
	}
	if len(calls) != 2 || calls[0] == calls[1] {
		t.Fatalf("call IDs = %v, want two distinct IDs", calls)
	}
	if fmt.Sprint(calls) != fmt.Sprint(results) {
		t.Errorf("results %v do not match calls %v", results, calls)
	}
}

func TestModelsPageLimit(t *testing.T) {
	t.Parallel()
	_, opts := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"data":[{"id":"m"}],"has_more":true,"last_id":"m"}`)
	})
	_, err := anthropic.New(opts...).Models(t.Context())
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Kind != core.ErrorKindProtocol {
		t.Errorf("error = %v, want a protocol error", err)
	}
}

func TestHeaderCannotOverrideContentType(t *testing.T) {
	t.Parallel()
	got := make(chan string, 1)
	_, opts := serve(t, func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get("Content-Type")
		_, _ = fmt.Fprint(w, `{"data":[]}`)
	})
	c := anthropic.New(append(opts, anthropic.WithHeader("Content-Type", "text/plain"))...)
	if _, err := c.Models(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ct := <-got; ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}

func TestBaseURLUserinfoIsHidden(t *testing.T) {
	t.Parallel()
	c := anthropic.New(anthropic.WithBaseURL("https://user:hunter2@example.com"))
	if s := c.String(); strings.Contains(s, "hunter2") || strings.Contains(s, "user:") {
		t.Errorf("String() = %s leaks userinfo", s)
	}
	bad := anthropic.New(anthropic.WithBaseURL("ftp://user:hunter2@example.com"))
	_, err := bad.Generate(t.Context(), userReq("x"))
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error = %v, want one without the password", err)
	}
}
