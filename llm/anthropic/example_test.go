package anthropic_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
)

// fakeAPI starts a local server that answers every request with body, so
// the examples run without network access. Real code uses the default base
// URL and a real key and need no WithHTTPClient; the examples pass the
// local server's client to keep the fake apart from http.DefaultTransport.
func fakeAPI(contentType, body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, body)
	}))
}

// Generate sends one request and waits for the complete reply.
func Example() {
	srv := fakeAPI("application/json", `{"id":"msg_1","model":"claude-opus-5-5",
    "content":[{"type":"text","text":"Hello!"}],"stop_reason":"end_turn",
    "usage":{"input_tokens":9,"output_tokens":3}}`)
	defer srv.Close()

	c := anthropic.New(anthropic.WithAPIKey("sk-ant-example"), anthropic.WithBaseURL(srv.URL),
		anthropic.WithHTTPClient(srv.Client()))
	resp, err := c.Generate(context.Background(), &core.Request{
		Model:    "claude-opus-5-5",
		System:   []core.Part{core.Text("You are terse.")},
		Messages: []core.Message{core.User("Say hello.")},
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(resp.Text(), resp.Stop, *resp.Usage.Output)
	// Output: Hello! end_turn 3
}

// Stream yields events as the reply arrives; core.Collect folds them into
// a Response. Here the events are printed as they come.
func ExampleClient_Stream() {
	srv := fakeAPI("text/event-stream", `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","model":"claude-opus-5-5"}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}

event: message_stop
data: {"type":"message_stop"}

`)
	defer srv.Close()

	c := anthropic.New(anthropic.WithBaseURL(srv.URL), anthropic.WithHTTPClient(srv.Client()))
	req := &core.Request{Model: "claude-opus-5-5", Messages: []core.Message{core.User("Hi")}}
	for ev, err := range c.Stream(context.Background(), req) {
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		if ev.Kind == core.EventDelta {
			fmt.Printf("%q ", ev.Delta)
		}
	}
	fmt.Println()
	// Output: "Hel" "lo"
}

// A tool-use turn: the model asks for a call, the caller runs it and
// sends the result back together with the assistant message, whose
// thinking signatures and other opaque blocks are replayed as they came.
func ExampleClient_Generate_tools() {
	srv := fakeAPI("application/json", `{"id":"msg_2","model":"claude-opus-5-5",
    "content":[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"Paris"}}],
    "stop_reason":"tool_use"}`)
	defer srv.Close()

	c := anthropic.New(anthropic.WithBaseURL(srv.URL), anthropic.WithHTTPClient(srv.Client()))
	req := &core.Request{
		Model:    "claude-opus-5-5",
		Messages: []core.Message{core.User("Weather in Paris?")},
		Tools: []core.Tool{{
			Name:        "get_weather",
			Description: "Current weather for a city.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
		}},
	}
	resp, err := c.Generate(context.Background(), req)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	for _, call := range resp.ToolCalls() {
		var args struct{ City string }
		_ = call.Decode(&args)
		fmt.Println(resp.Stop, call.Name, args.City)
		// Next turn: req.Messages = append(req.Messages, resp.Message(),
		//   core.Message{Role: core.RoleTool, Parts: []core.Part{
		//       core.ToolResultText(call.ID, "18C", false)}})
	}
	// Output: tool_use get_weather Paris
}

// Failures are *core.Error values: branch on the kind with errors.Is and
// read the details with errors.As.
func ExampleClient_Generate_errors() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
	}))
	defer srv.Close()

	c := anthropic.New(anthropic.WithBaseURL(srv.URL), anthropic.WithHTTPClient(srv.Client()))
	_, err := c.Generate(context.Background(), &core.Request{Model: "m", Messages: []core.Message{core.User("Hi")}})
	var ce *core.Error
	if errors.Is(err, core.ErrRateLimited) && errors.As(err, &ce) {
		fmt.Println(ce.Status, ce.RetryAfter, ce.Retryable())
	}
	// Output: 429 30s true
}

// An Anthropic-compatible endpoint is a base URL, a provider name and,
// where needed, a header.
func ExampleWithBaseURL() {
	c := anthropic.New(
		anthropic.WithName("deepseek"),
		anthropic.WithBaseURL("https://api.deepseek.com/anthropic"),
		anthropic.WithAPIKey("sk-example"),
	)
	fmt.Println(c.Name())
	fmt.Println(c) // the key is never printed
	// Output:
	// deepseek
	// anthropic.Client{name: "deepseek", base_url: "https://api.deepseek.com/anthropic"}
}

// Models lists what the API offers, with the capabilities it reports.
func ExampleClient_Models() {
	srv := fakeAPI("application/json", `{"data":[{"id":"claude-opus-5-5","display_name":"Claude Opus 5.5",
    "max_input_tokens":1000000,"max_tokens":128000,"capabilities":{"image_input":{"supported":true}}}],"has_more":false}`)
	defer srv.Close()

	models, err := anthropic.New(anthropic.WithBaseURL(srv.URL), anthropic.WithHTTPClient(srv.Client())).Models(context.Background())
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	m := models[0]
	fmt.Println(m.ID, *m.ContextWindow, m.Capabilities.Vision, m.Capabilities.PDF)
	// Output: claude-opus-5-5 1000000 yes unknown
}
