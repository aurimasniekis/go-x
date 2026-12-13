package anthropic_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
)

func errorsIs(err, target error) bool { return errors.Is(err, target) }

func TestStreamThinkingAndTools(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	_, opts := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("anthropic-ratelimit-requests-remaining", "7")
		sseReply(rec, readFixture(t, "stream_thinking_tool.sse"))(w, r)
	})
	c := anthropic.New(opts...)
	resp, events, err := collect(t, c, userReq("weather"))
	if err != nil {
		t.Fatal(err)
	}
	if err := coretest.ValidateEvents(events); err != nil {
		t.Errorf("ValidateEvents: %v", err)
	}
	checkThinkingToolResponse(t, resp)
	if got := resp.Parts[0].Reasoning.Text; got != "Need the weather." {
		t.Errorf("reasoning = %q", got)
	}
	if got := resp.Parts[3].Text; got != "Checking now." {
		t.Errorf("text = %q", got)
	}
	if resp.ID != "msg_01Stream" || resp.RateLimits == nil || *resp.RateLimits.RequestsRemaining != 7 {
		t.Errorf("response = %+v", resp)
	}
	unknown := 0
	for _, ev := range events {
		if ev.Kind == core.EventUnknown {
			unknown++
			if !strings.Contains(string(ev.Raw), "citations_delta") {
				t.Errorf("unknown event raw = %s", ev.Raw)
			}
		}
	}
	if unknown != 1 {
		t.Errorf("%d unknown events, want the citations delta only", unknown)
	}
	body, h := rec.last(t)
	if !strings.Contains(string(body), `"stream":true`) || h.Get("Accept") != "text/event-stream" {
		t.Errorf("stream request = %s, Accept %q", body, h.Get("Accept"))
	}
}

func TestStreamFailures(t *testing.T) {
	t.Parallel()
	head := sseEvents("message_start", `{"type":"message_start","message":{"id":"m","model":"x"}}`,
		"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"par"}}`)
	cases := []struct {
		name     string
		sse      string
		kind     core.ErrorKind
		executed bool
		events   int
	}{
		{"error_event", head + sseEvents("error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`), core.ErrorKindOverloaded, true, 3},
		{"truncated", head, core.ErrorKindProtocol, true, 3},
		{"empty", "", core.ErrorKindProtocol, true, 0},
		{"bad_json", sseEvents("message_start", "{nope"), core.ErrorKindProtocol, true, 0},
		{"before_start", sseEvents("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text"}}`), core.ErrorKindProtocol, true, 0},
		{"delta_without_block", sseEvents("message_start", `{"type":"message_start","message":{"id":"m"}}`, "content_block_delta", `{"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":"x"}}`), core.ErrorKindProtocol, true, 1},
		{"api_error_event", sseEvents("message_start", `{"type":"message_start","message":{"id":"m"}}`, "error", `{"type":"error","error":{"type":"api_error","message":"oops"}}`), core.ErrorKindUpstream, true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, opts := serve(t, sseReply(&recorder{}, tc.sse))
			_, events, err := collect(t, anthropic.New(opts...), userReq("x"))
			var ce *core.Error
			if !errors.As(err, &ce) {
				t.Fatalf("error = %v, want *core.Error", err)
			}
			if ce.Kind != tc.kind || ce.Executed != tc.executed {
				t.Errorf("error = %+v, want kind %s executed %v", ce, tc.kind, tc.executed)
			}
			if len(events) != tc.events {
				t.Errorf("%d events before the error, want %d", len(events), tc.events)
			}
		})
	}
}

func TestStreamIdleTimeout(t *testing.T) {
	t.Parallel()
	fake := clock.NewFake(time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC))
	_, opts := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, sseEvents("message_start", `{"type":"message_start","message":{"id":"m"}}`))
		flush(w)
		<-r.Context().Done()
	})
	c := anthropic.New(append(opts, anthropic.WithClock(fake), anthropic.WithIdleTimeout(time.Minute))...)
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		first := true
		for _, err := range c.Stream(t.Context(), userReq("x")) {
			if err != nil {
				done <- err
				return
			}
			if first {
				first = false
				close(started)
			}
		}
		done <- nil
	}()
	<-started // the stream has delivered data, so the idle clock is running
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

func TestStreamEventTooLarge(t *testing.T) {
	t.Parallel()
	big := sseEvents("message_start", `{"type":"message_start","message":{"id":"`+strings.Repeat("x", 2000)+`"}}`)
	_, opts := serve(t, sseReply(&recorder{}, big))
	_, _, err := collect(t, anthropic.New(append(opts, anthropic.WithMaxEventSize(512))...), userReq("x"))
	if !errors.Is(err, core.ErrProtocol) {
		t.Errorf("error = %v, want protocol", err)
	}
}

func TestStreamBreakStopsRequest(t *testing.T) {
	t.Parallel()
	closed := make(chan struct{})
	_, opts := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, sseEvents("message_start", `{"type":"message_start","message":{"id":"m"}}`))
		flush(w)
		<-r.Context().Done()
		close(closed)
	})
	c := anthropic.New(opts...)
	for _, err := range c.Stream(t.Context(), userReq("x")) {
		if err != nil {
			t.Fatal(err)
		}
		break
	}
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the request was not canceled after the caller stopped iterating")
	}
}
