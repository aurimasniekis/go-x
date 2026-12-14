package gemini_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/gemini"
)

// fakeAPI starts a local server standing in for the Gemini API, so the
// examples run without a network or a key. It answers with the given
// bodies in order; a body starting with "data:" is sent as a stream.
func fakeAPI(bodies ...string) (*httptest.Server, *gemini.Client) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		body := bodies[min(n, len(bodies)-1)]
		n++
		if strings.HasPrefix(body, "data:") {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		_, _ = io.WriteString(w, body)
	}))
	// In real code: gemini.New(gemini.WithAPIKey(os.Getenv("GEMINI_API_KEY"))).
	client, err := gemini.New(gemini.WithBaseURL(srv.URL), gemini.WithAPIKey("example-key"))
	if err != nil {
		panic(err)
	}
	return srv, client
}

// Generate sends a request and reads the complete reply. The client is a
// [core.Provider]: code written against that interface works with every
// adapter.
func Example() {
	srv, client := fakeAPI(`{
  "candidates": [{"content": {"role": "model", "parts": [{"text": "4"}]}, "finishReason": "STOP"}],
  "usageMetadata": {"promptTokenCount": 12, "candidatesTokenCount": 1},
  "modelVersion": "gemini-2.5-flash"
}`)
	defer srv.Close()

	var provider core.Provider = client
	resp, err := provider.Generate(context.Background(), &core.Request{
		Model:    "gemini-2.5-flash",
		System:   []core.Part{core.Text("Answer with a number only.")},
		Messages: []core.Message{core.User("What is 2+2?")},
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(resp.Text(), resp.Stop, *resp.Usage.Input, *resp.Usage.Output)
	// Output: 4 end_turn 12 1
}

// Stream yields text as the API sends it. Breaking out of the loop cancels
// the request.
func ExampleClient_Stream() {
	srv, client := fakeAPI(
		"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Hel\"}]}}]}\n\n" +
			"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"lo!\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	defer srv.Close()

	req := &core.Request{Model: "gemini-2.5-flash", Messages: []core.Message{core.User("Say hello.")}}
	for ev, err := range client.Stream(context.Background(), req) {
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		if ev.Kind == core.EventDelta {
			fmt.Print(ev.Delta)
		}
		if ev.Kind == core.EventStop {
			fmt.Println("\nstop:", ev.Stop)
		}
	}
	// Output:
	// Hello!
	// stop: end_turn
}

// A tool round trip: run the model's call, then send the result back with
// the assistant message of the first reply. Gemini sends no call IDs, so
// the adapter makes stable ones, and the thought signature the model
// attached (kept as a sealed part) goes back unchanged inside Message.
func ExampleClient_Generate_tools() {
	srv, client := fakeAPI(
		`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"get_weather","args":{"city":"Paris"}},"thoughtSignature":"c2ln"}]},"finishReason":"STOP"}]}`,
		`{"candidates":[{"content":{"parts":[{"text":"It is 21 degrees in Paris."}]},"finishReason":"STOP"}]}`,
	)
	defer srv.Close()

	ctx := context.Background()
	req := &core.Request{
		Model:    "gemini-2.5-flash",
		Messages: []core.Message{core.User("Weather in Paris?")},
		Tools: []core.Tool{{
			Name: "get_weather", Description: "Weather for a city.",
			Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`),
		}},
	}
	resp, err := client.Generate(ctx, req)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	call := resp.ToolCalls()[0]
	var args struct{ City string }
	_ = call.Decode(&args)
	fmt.Println(resp.Stop, call.Name, args.City)

	req.Messages = append(req.Messages, resp.Message(), core.Message{
		Role:  core.RoleTool,
		Parts: []core.Part{core.ToolResultText(call.ID, `{"temp_c": 21}`, false)},
	})
	resp, err = client.Generate(ctx, req)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(resp.Text())
	// Output:
	// tool_use get_weather Paris
	// It is 21 degrees in Paris.
}

// Structured output: ask for JSON matching a schema and decode it into a Go
// type with [core.DecodeJSON].
func ExampleClient_Generate_structuredOutput() {
	srv, client := fakeAPI(`{"candidates":[{"content":{"parts":[{"text":"{\"name\":\"Ada\",\"age\":36}"}]},"finishReason":"STOP"}]}`)
	defer srv.Close()

	resp, err := client.Generate(context.Background(), &core.Request{
		Model:    "gemini-2.5-flash",
		Messages: []core.Message{core.User("Describe Ada Lovelace.")},
		ResponseFormat: &core.ResponseFormat{
			Kind:   core.FormatJSONSchema,
			Schema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"age":{"type":"integer"}}}`),
		},
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	person, err := core.DecodeJSON[struct {
		Name string `json:"name"`
		Age  int    `json:"age"`
	}](resp)
	fmt.Println(person.Name, person.Age, err)
	// Output: Ada 36 <nil>
}

// Thinking: Reasoning asks for thought summaries, which arrive as reasoning
// parts; the answer is the text parts.
func ExampleClient_Generate_thinking() {
	srv, client := fakeAPI(`{
  "candidates": [{"content": {"parts": [
    {"text": "Add the numbers.", "thought": true}, {"text": "The sum is 5."}]}, "finishReason": "STOP"}],
  "usageMetadata": {"promptTokenCount": 8, "candidatesTokenCount": 5, "thoughtsTokenCount": 30}
}`)
	defer srv.Close()

	resp, err := client.Generate(context.Background(), &core.Request{
		Model:     "gemini-2.5-flash",
		Messages:  []core.Message{core.User("2+3?")},
		Reasoning: &core.ReasoningConfig{Effort: core.EffortLow, Summary: true},
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	for _, p := range resp.Parts {
		if p.Kind == core.PartReasoning {
			fmt.Println("thought:", p.Reasoning.Text)
		}
	}
	fmt.Println("answer:", resp.Text(), "| thinking tokens:", *resp.Usage.Reasoning)
	// The effort became a thinking budget; the response says so.
	fmt.Println(resp.Losses[0].Feature, resp.Losses[0].Severity)
	// Output:
	// thought: Add the numbers.
	// answer: The sum is 5. | thinking tokens: 30
	// reasoning.effort approximate
}

// Models lists the models that can generate content.
func ExampleClient_Models() {
	srv, client := fakeAPI(`{"models": [{
  "name": "models/gemini-2.5-flash", "displayName": "Gemini 2.5 Flash",
  "inputTokenLimit": 1048576, "outputTokenLimit": 65536,
  "supportedGenerationMethods": ["generateContent"], "thinking": true}]}`)
	defer srv.Close()

	models, err := client.Models(context.Background())
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	for _, m := range models {
		fmt.Println(m.ID, *m.ContextWindow, m.Capabilities.Reasoning)
	}
	// Output: gemini-2.5-flash 1048576 yes
}

// Failures are [*core.Error] values: branch on the kind with errors.Is.
func ExampleClient_Generate_errors() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"code":429,"message":"Resource exhausted.","status":"RESOURCE_EXHAUSTED"}}`)
	}))
	defer srv.Close()
	client, _ := gemini.New(gemini.WithBaseURL(srv.URL))

	_, err := client.Generate(context.Background(), &core.Request{
		Model: "gemini-2.5-flash", Messages: []core.Message{core.User("Hi")},
	})
	var ce *core.Error
	if errors.Is(err, core.ErrRateLimited) && errors.As(err, &ce) {
		fmt.Println("rate limited, retry in", ce.RetryAfter, "| safe to repeat:", ce.Retryable())
	}
	// Output: rate limited, retry in 7s | safe to repeat: true
}

// New reports an invalid option with [gemini.ErrInvalidOption].
func ExampleNew() {
	_, err := gemini.New(gemini.WithBaseURL("not a url"))
	fmt.Println(errors.Is(err, gemini.ErrInvalidOption))
	// Output: true
}

// WithBearerTokenFunc authenticates with an OAuth 2.0 access token instead
// of an API key; the function is called for every request, so it can
// refresh tokens.
func ExampleWithBearerTokenFunc() {
	client, err := gemini.New(gemini.WithBearerTokenFunc(func(ctx context.Context) (string, error) {
		return "ya29.token-from-your-credential-source", nil
	}))
	fmt.Println(client.Name(), err)
	// Output: gemini <nil>
}
