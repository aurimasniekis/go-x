package openaichat_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/openaichat"
)

const secretKey = "sk-SECRETVALUE"

func TestClientNeverFormatsTheKey(t *testing.T) {
	t.Parallel()
	c, err := openaichat.New(openaichat.WithDialect(openaichat.OpenAI()), openaichat.WithAPIKey(secretKey))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("client", "c", c, "v", *c)
	outs := []string{
		fmt.Sprintf("%v %+v %#v %s %d", c, c, c, c, c),
		fmt.Sprintf("%v %+v %#v %s", *c, *c, *c, *c),
		buf.String(),
	}
	for _, out := range outs {
		if strings.Contains(out, secretKey) {
			t.Errorf("output leaks the key: %s", out)
		}
	}
	if !strings.Contains(buf.String(), "openai") {
		t.Errorf("log output = %s, want the dialect", buf.String())
	}
}

func TestStreamWholeToolCallsWithoutIndex(t *testing.T) {
	t.Parallel()
	sse := "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[" +
		"{\"function\":{\"name\":\"a\",\"arguments\":\"{\\\"x\\\":1}\"}}," +
		"{\"function\":{\"name\":\"b\",\"arguments\":\"{\\\"y\\\":2}\"}}]}}]}\n\n" +
		"data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
	c := newClient(t, openaichat.Ollama(), statusHandler(200, http.Header{"Content-Type": {"text/event-stream"}}, sse))
	resp, err := core.Collect(c.Stream(t.Context(), simpleRequest()))
	if err != nil {
		t.Fatal(err)
	}
	want := `call:call_0:a:{"x":1} call:call_1:b:{"y":2} stop=tool_use`
	if got := summarize(resp); !strings.HasPrefix(got, want) {
		t.Errorf("stream = %s, want prefix %s", got, want)
	}
}

func TestAssistantReasoningWithoutHistoryFieldIsALoss(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		d    openaichat.Dialect
		loss bool
	}{
		{"openai drops", openaichat.OpenAI(), true},
		{"deepseek replays", openaichat.DeepSeek(), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := newClient(t, tt.d, serveFixture(t, "response/openai_basic.json", "application/json"))
			req := simpleRequest()
			req.AllowLosses = true
			req.Messages = []core.Message{core.User("hi"), {Role: core.RoleAssistant, Parts: []core.Part{
				{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: "thinking"}}, core.Text("hello"),
			}}, core.User("again")}
			resp, err := c.Generate(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			got := slices.ContainsFunc(resp.Losses, func(l core.Loss) bool {
				return l.Feature == "assistant.reasoning" && l.Severity == core.SeverityDrop
			})
			if got != tt.loss {
				t.Errorf("assistant.reasoning loss = %v, want %v (losses %+v)", got, tt.loss, resp.Losses)
			}
		})
	}
}

func TestStreamUnknownKeysAlongsideContent(t *testing.T) {
	t.Parallel()
	sse := "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\",\"annotations\":[{\"type\":\"url_citation\"}]}}]}\n\n" +
		"data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
	c := newClient(t, openaichat.OpenAI(), statusHandler(200, http.Header{"Content-Type": {"text/event-stream"}}, sse))
	var unknown []core.Event
	var text bool
	for ev, err := range c.Stream(t.Context(), simpleRequest()) {
		if err != nil {
			t.Fatal(err)
		}
		text = text || ev.Kind == core.EventDelta
		if ev.Kind == core.EventUnknown {
			unknown = append(unknown, ev)
		}
	}
	if !text || len(unknown) != 1 || !strings.Contains(string(unknown[0].Raw), "url_citation") {
		t.Errorf("text = %v, unknown events = %+v, want one carrying the annotation", text, unknown)
	}
}

func TestNumericInBandErrorCode(t *testing.T) {
	t.Parallel()
	sse := "data: {\"error\":{\"code\":429,\"message\":\"slow down\"}}\n\n"
	c := newClient(t, openaichat.OpenRouter(), statusHandler(200, http.Header{"Content-Type": {"text/event-stream"}}, sse))
	_, err := core.Collect(c.Stream(t.Context(), simpleRequest()))
	if !errors.Is(err, core.ErrRateLimited) {
		t.Errorf("error = %v, want a rate-limited error", err)
	}
}

func TestKeyWithControlCharacter(t *testing.T) {
	t.Parallel()
	c := newClient(t, openaichat.OpenAI(), statusHandler(200, nil, "{}"),
		openaichat.WithKeyFunc(func(context.Context) (string, error) { return "bad\nkey", nil }))
	_, err := c.Generate(t.Context(), simpleRequest())
	var ce *core.Error
	if !errors.Is(err, core.ErrAuthentication) || !errors.As(err, &ce) || ce.Executed {
		t.Errorf("error = %v, want an unexecuted authentication error", err)
	}
	if err != nil && strings.Contains(err.Error(), "bad") {
		t.Errorf("error leaks the key: %v", err)
	}
}

func TestUserMessageWithoutCarriablePartsIsSentEmpty(t *testing.T) {
	t.Parallel()
	rec := &capture{}
	c := newClient(t, openaichat.OpenAI(), rec)
	req := simpleRequest()
	req.AllowLosses = true
	req.Messages = []core.Message{{Role: core.RoleUser, Parts: []core.Part{{Kind: core.PartImage, Media: &core.Media{FileID: "file-1"}}}}}
	resp, _ := c.Generate(t.Context(), req)
	if !strings.Contains(string(rec.Body()), `"content":""`) || strings.Contains(string(rec.Body()), "null") {
		t.Errorf("body = %s, want an empty string content, not null", rec.Body())
	}
	if resp == nil || !slices.ContainsFunc(resp.Losses, func(l core.Loss) bool { return l.Feature == "user.content" }) {
		t.Errorf("response = %+v, want a user.content loss", resp)
	}
}
