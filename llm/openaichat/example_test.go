package openaichat_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/openaichat"
)

// replyServer starts a local server that answers every request with body,
// standing in for the real API so the examples run offline.
func replyServer(status int, contentType, body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
}

// Generate sends a request and returns the whole reply. Here a local
// server stands in for the API; with a real one, drop WithBaseURL and the
// dialect's base URL is used.
func Example() {
	srv := replyServer(200, "application/json", `{"id":"chatcmpl-1","model":"gpt-example", "choices":[{"index":0,"message":{"role":"assistant","content":"Four."},"finish_reason":"stop"}], "usage":{"prompt_tokens":14,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":10}}}`)
	defer srv.Close()

	client, err := openaichat.New(
		openaichat.WithDialect(openaichat.OpenAI()),
		openaichat.WithBaseURL(srv.URL),
		openaichat.WithAPIKey("sk-example"),
	)
	if err != nil {
		panic(err)
	}
	resp, err := client.Generate(context.Background(), &core.Request{
		Model:    "gpt-example",
		System:   []core.Part{core.Text("You are terse.")},
		Messages: []core.Message{core.User("What is 2+2?")},
	})
	if err != nil {
		panic(err)
	}
	uncached := resp.Usage.UncachedInput()
	fmt.Println(resp.Text(), resp.Stop, *resp.Usage.Input, *uncached)
	// Output: Four. end_turn 14 4
}

// Stream yields events as they arrive: start, then parts with deltas, usage
// and a stop. Reasoning text from DeepSeek-style "reasoning_content"
// arrives as its own part before the answer.
func ExampleClient_Stream() {
	srv := replyServer(200, "text/event-stream", "data: {\"id\":\"c1\",\"model\":\"deepseek-example\",\"choices\":[{\"delta\":{\"reasoning_content\":\"Greet.\"}}]}\n\n"+
		"data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n"+
		"data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}]}\n\n"+
		"data: [DONE]\n\n")
	defer srv.Close()

	client, err := openaichat.New(
		openaichat.WithDialect(openaichat.DeepSeek()), openaichat.WithBaseURL(srv.URL), openaichat.WithAPIKey("sk-example"),
	)
	if err != nil {
		panic(err)
	}
	req := &core.Request{Model: "deepseek-example", Messages: []core.Message{core.User("Say hello.")}}
	for ev, err := range client.Stream(context.Background(), req) {
		if err != nil {
			panic(err)
		}
		switch ev.Kind {
		case core.EventPartStart:
			fmt.Println("part", ev.Index, ev.Part.Kind)
		case core.EventDelta:
			fmt.Printf("delta %q\n", ev.Delta)
		case core.EventStop:
			fmt.Println("stop", ev.Stop)
		case core.EventStart, core.EventPartStop, core.EventUsage, core.EventUnknown:
		}
	}
	// Output:
	// part 0 reasoning
	// delta "Greet."
	// part 1 text
	// delta "Hel"
	// delta "lo"
	// stop end_turn
}

// A tool call arrives as a part whose arguments are streamed as JSON
// fragments; core.Collect folds them, and ToolCall.Decode parses them.
func ExampleClient_Generate_toolCall() {
	srv := replyServer(200, "application/json", `{"id":"c1","model":"m","choices":[{"index":0, "message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function", "function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]},"finish_reason":"tool_calls"}]}`)
	defer srv.Close()

	client, err := openaichat.New(openaichat.WithDialect(openaichat.Ollama()), openaichat.WithBaseURL(srv.URL))
	if err != nil {
		panic(err)
	}
	resp, err := client.Generate(context.Background(), &core.Request{
		Model:    "llama-example",
		Messages: []core.Message{core.User("Weather in Paris?")},
		Tools: []core.Tool{{
			Name: "get_weather", Description: "Weather for a city.",
			Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`),
		}},
	})
	if err != nil {
		panic(err)
	}
	for _, call := range resp.ToolCalls() {
		var args struct{ City string }
		if err := call.Decode(&args); err != nil {
			panic(err)
		}
		fmt.Println(resp.Stop, call.Name, args.City)
	}
	// Output: tool_use get_weather Paris
}

// Errors are *core.Error values: branch on the kind with errors.Is, read
// the details with errors.As. Retry-After is parsed for you.
func ExampleClient_Generate_rateLimited() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"Rate limit reached","type":"rate_limit_exceeded"}}`)
	}))
	defer srv.Close()

	client, err := openaichat.New(openaichat.WithDialect(openaichat.OpenAI()), openaichat.WithBaseURL(srv.URL), openaichat.WithAPIKey("sk-example"))
	if err != nil {
		panic(err)
	}
	_, err = client.Generate(context.Background(), &core.Request{Model: "m", Messages: []core.Message{core.User("hi")}})
	if errors.Is(err, core.ErrRateLimited) {
		var ce *core.Error
		errors.As(err, &ce)
		fmt.Println(ce.Status, ce.RetryAfter, ce.Retryable())
	}
	// Output: 429 7s true
}

// A request feature the dialect cannot carry is reported, not silently
// dropped. DeepSeek has no json_schema response format: the call fails
// unless AllowLosses is set, and then the loss is listed on the response.
func ExampleClient_Generate_losses() {
	srv := replyServer(200, "application/json", `{"id":"c1","model":"m","choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`)
	defer srv.Close()

	client, err := openaichat.New(openaichat.WithDialect(openaichat.DeepSeek()), openaichat.WithBaseURL(srv.URL), openaichat.WithAPIKey("sk-example"))
	if err != nil {
		panic(err)
	}
	req := &core.Request{
		Model: "deepseek-example", Messages: []core.Message{core.User("Reply with JSON.")},
		ResponseFormat: &core.ResponseFormat{Kind: core.FormatJSONSchema, Schema: json.RawMessage(`{"type":"object"}`)},
	}
	_, err = client.Generate(context.Background(), req)
	var le *core.LossError
	fmt.Println(errors.As(err, &le), errors.Is(err, core.ErrUnsupported))

	req.AllowLosses = true
	resp, err := client.Generate(context.Background(), req)
	if err != nil {
		panic(err)
	}
	fmt.Println(resp.Losses[0].Feature, resp.Losses[0].Severity)
	// Output:
	// true true
	// response_format.json_schema reject
}

// A Dialect is a plain value: start from a preset and change what differs
// for a server that is almost the same, such as a hosted OpenAI-compatible
// service that expects max_tokens.
func ExampleDialect() {
	d := openaichat.OpenAI()
	d.Name, d.BaseURL = "example-host", "https://llm.example.com/v1"
	d.LegacyMaxTokens = true
	d.Documents, d.PromptCacheKey, d.ServiceTier, d.Metadata = false, false, false, false

	client, err := openaichat.New(openaichat.WithDialect(d), openaichat.WithAPIKey("sk-example"))
	if err != nil {
		panic(err)
	}
	fmt.Println(client.Name())
	// Output: example-host
}

// OpenRouterRouting builds the "provider" routing object, sent through
// Request.Extra.
func ExampleOpenRouterRouting() {
	noFallbacks := false
	extra := map[string]json.RawMessage{
		"provider": openaichat.OpenRouterRouting(openaichat.Routing{
			Order: []string{"example-a", "example-b"}, AllowFallbacks: &noFallbacks, DataCollection: "deny",
		}),
	}
	fmt.Println(string(extra["provider"]))
	// Output: {"order":["example-a","example-b"],"allow_fallbacks":false,"data_collection":"deny"}
}

// Models lists what the endpoint serves, with whatever it reports about
// each model. OpenRouter also reports prices, which core can turn into an
// exact cost.
func ExampleClient_Models() {
	srv := replyServer(200, "application/json", `{"data":[{"id":"vendor/model-a","context_length":200000, "pricing":{"prompt":"0.000003","completion":"0.000015"},"supported_parameters":["tools"]}]}`)
	defer srv.Close()

	client, err := openaichat.New(openaichat.WithDialect(openaichat.OpenRouter()), openaichat.WithBaseURL(srv.URL), openaichat.WithAPIKey("sk-example"))
	if err != nil {
		panic(err)
	}
	models, err := client.Models(context.Background())
	if err != nil {
		panic(err)
	}
	m := models[0]
	cost, err := m.Pricing.Cost(core.Usage{Input: core.Int64(1000), Output: core.Int64(200)})
	if err != nil {
		panic(err)
	}
	fmt.Println(m.ID, *m.ContextWindow, m.Capabilities.Tools, cost)
	// Output: vendor/model-a 200000 yes 0.006 USD
}
