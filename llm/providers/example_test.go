package providers_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/providers"
)

// replyServer answers every request with a canned JSON body, standing in for
// the real API so the examples run offline.
func replyServer(body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
}

// Open turns a preset name into a core.Provider. Here WithBaseURL points
// DeepSeek's preset at a local stand-in; with a real key, use
// WithKeyFromEnv and drop WithBaseURL.
func Example() {
	srv := replyServer(`{"id":"c1","model":"deepseek-chat","choices":[{"index":0,"message":{"role":"assistant","content":"Four."},"finish_reason":"stop"}]}`)
	defer srv.Close()

	p, err := providers.Open("deepseek", providers.WithAPIKey("sk-example"), providers.WithBaseURL(srv.URL))
	if err != nil {
		panic(err)
	}
	resp, err := p.Generate(context.Background(), &core.Request{
		Model:    "deepseek-chat",
		Messages: []core.Message{core.User("What is 2+2?")},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(p.Name(), resp.Text())
	// Output: deepseek Four.
}

// Open reads the key from the variable the preset names when
// WithKeyFromEnv is given. WithEnv replaces os.Getenv, here for a
// self-contained example.
func ExampleWithKeyFromEnv() {
	env := map[string]string{"OPENROUTER_API_KEY": "sk-example"}
	lookup := func(k string) string { return env[k] }

	_, err := providers.Open("openrouter", providers.WithKeyFromEnv(), providers.WithEnv(lookup))
	fmt.Println(err)

	_, err = providers.Open("xai", providers.WithKeyFromEnv(), providers.WithEnv(lookup))
	fmt.Println(err)
	// Output:
	// <nil>
	// providers: missing API key: environment variable XAI_API_KEY is empty for provider "xai"
}

// Parse splits a "provider:model" reference. Only the first colon
// separates; the model keeps its own.
func ExampleParse() {
	provider, model, err := providers.Parse("ollama:llama3:8b")
	fmt.Println(provider, model, err)
	// Output: ollama llama3:8b <nil>
}

// FromConfig builds a provider from a serialisable Config: a preset plus
// overrides, or any compatible endpoint. Keys are never part of a Config.
func ExampleFromConfig() {
	p, err := providers.FromConfig(providers.Config{
		Name:    "together",
		Kind:    providers.KindOpenAIChat,
		BaseURL: "https://api.together.example/v1",
		KeyEnv:  "TOGETHER_API_KEY",
		Headers: map[string]string{"X-Team": "research"},
	}, providers.WithAPIKey("sk-example"))
	if err != nil {
		panic(err)
	}
	fmt.Println(p.Name())
	// Output: together
}

// Names lists the presets Open accepts.
func ExampleNames() {
	fmt.Println(providers.Names())
	// Output: [anthropic deepseek deepseek-anthropic gemini lmstudio ollama openai openai-chat openrouter vllm xai]
}

// OpenJev opens the Jev decision client, which is a preset but not a chat
// provider.
func ExampleOpenJev() {
	c, err := providers.OpenJev(context.Background(), providers.WithAPIKey("sk-example"))
	fmt.Println(c != nil, err)
	// Output: true <nil>
}
