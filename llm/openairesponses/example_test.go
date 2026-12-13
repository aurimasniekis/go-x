package openairesponses_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/openairesponses"
)

// replyServer serves the given bodies one per request, in order, and
// records the request bodies. The examples use it instead of the real API.
func replyServer(replies ...string) (*httptest.Server, *[]string) {
	var mu sync.Mutex
	var seen []string
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, string(body))
		reply := replies[min(n, len(replies)-1)]
		n++
		mu.Unlock()
		if strings.HasPrefix(reply, "data:") || strings.HasPrefix(reply, "event:") {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		_, _ = fmt.Fprint(w, reply)
	}))
	return srv, &seen
}

// Generate sends a request and returns the complete reply. Point
// WithBaseURL at any server that speaks the Responses API; the default is
// the OpenAI API.
func Example() {
	srv, _ := replyServer(
		`{"id":"resp_1","model":"some-model","status":"completed",` +
			`"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello!"}]}],` +
			`"usage":{"input_tokens":9,"output_tokens":3}}`)
	defer srv.Close()

	c := openairesponses.New(
		openairesponses.WithBaseURL(srv.URL),
		openairesponses.WithAPIKey("example-key"),
	)
	resp, err := c.Generate(context.Background(), &core.Request{
		Model:    "some-model",
		System:   []core.Part{core.Text("You are terse.")},
		Messages: []core.Message{core.User("Say hello.")},
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(resp.Text(), resp.Stop, *resp.Usage.Input, *resp.Usage.Output)
	// Output: Hello! end_turn 9 3
}

// Stream yields events as the reply arrives: text arrives as deltas of the
// part opened by a part_start event.
func ExampleClient_Stream() {
	srv, _ := replyServer(`event: response.created
data: {"type":"response.created","response":{"id":"resp_1","model":"some-model"}}

event: response.content_part.added
data: {"type":"response.content_part.added","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}

event: response.output_text.delta
data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"Hel"}

event: response.output_text.delta
data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"lo"}

event: response.completed
data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":5,"output_tokens":2}}}

`)
	defer srv.Close()

	c := openairesponses.New(openairesponses.WithBaseURL(srv.URL))
	req := &core.Request{Model: "some-model", Messages: []core.Message{core.User("Hi")}}
	for ev, err := range c.Stream(context.Background(), req) {
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		switch ev.Kind {
		case core.EventDelta:
			fmt.Printf("delta %q\n", ev.Delta)
		case core.EventStop:
			fmt.Println("stop", ev.Stop)
		case core.EventStart, core.EventPartStart, core.EventPartStop, core.EventUsage, core.EventUnknown:
		}
	}
	// Output:
	// delta "Hel"
	// delta "lo"
	// stop end_turn
}

// A tool call round trip: run the calls, then send the reply and the
// results back as history. Reasoning state (sealed parts) rides along in
// resp.Message() and is replayed untouched.
func ExampleClient_Generate_toolCalls() {
	srv, seen := replyServer(
		`{"status":"completed","output":[`+
			`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque"},`+
			`{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Paris\"}"}]}`,
		`{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"18C and sunny."}]}]}`,
	)
	defer srv.Close()

	c := openairesponses.New(openairesponses.WithBaseURL(srv.URL))
	ctx := context.Background()
	req := &core.Request{
		Model:    "some-model",
		Messages: []core.Message{core.User("Weather in Paris?")},
		Tools: []core.Tool{{
			Name: "get_weather", Description: "Weather for a city.",
			Parameters: []byte(`{"type":"object","properties":{"city":{"type":"string"}}}`),
		}},
		Reasoning: &core.ReasoningConfig{Effort: core.EffortLow},
	}
	resp, err := c.Generate(ctx, req)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	call := resp.ToolCalls()[0]
	fmt.Println(resp.Stop, call.Name, string(call.Arguments))

	req.Messages = append(req.Messages, resp.Message(), core.Message{
		Role:  core.RoleTool,
		Parts: []core.Part{core.ToolResultText(call.ID, "18C, sunny", false)},
	})
	resp, err = c.Generate(ctx, req)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(resp.Text())
	fmt.Println("reasoning replayed:", strings.Contains((*seen)[1], `"encrypted_content":"opaque"`))
	// Output:
	// tool_use get_weather {"city":"Paris"}
	// 18C and sunny.
	// reasoning replayed: true
}

// WithKeyFunc fetches the key per request, which suits rotation and
// vaults. A failing function stops the request before it is sent.
func ExampleWithKeyFunc() {
	srv, _ := replyServer(`{"status":"completed","output":[]}`)
	defer srv.Close()

	c := openairesponses.New(
		openairesponses.WithBaseURL(srv.URL),
		openairesponses.WithKeyFunc(func(context.Context) (string, error) { return "rotating-key", nil }),
	)
	_, err := c.Generate(context.Background(), &core.Request{Model: "m", Messages: []core.Message{core.User("hi")}})
	fmt.Println(err)
	// Output: <nil>
}

// WithStateless(false) leaves "store" to the server, for use with stored
// responses and previous_response_id (sent through Request.Extra).
func ExampleWithStateless() {
	srv, seen := replyServer(`{"status":"completed","output":[]}`)
	defer srv.Close()

	c := openairesponses.New(openairesponses.WithBaseURL(srv.URL), openairesponses.WithStateless(false))
	_, _ = c.Generate(context.Background(), &core.Request{
		Model:    "m",
		Messages: []core.Message{core.User("and then?")},
		Extra:    map[string]json.RawMessage{"previous_response_id": []byte(`"resp_0"`)},
	})
	fmt.Println(strings.Contains((*seen)[0], "previous_response_id"), strings.Contains((*seen)[0], "store"))
	// Output: true false
}

// Models lists the model IDs the server reports.
func ExampleClient_Models() {
	srv, _ := replyServer(`{"data":[{"id":"model-a"},{"id":"model-b"}]}`)
	defer srv.Close()

	models, err := openairesponses.New(openairesponses.WithBaseURL(srv.URL)).Models(context.Background())
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	for _, m := range models {
		fmt.Println(m.ID)
	}
	// Output:
	// model-a
	// model-b
}
