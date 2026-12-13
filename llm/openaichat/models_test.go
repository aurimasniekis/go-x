package openaichat_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/openaichat"
)

func TestModels(t *testing.T) {
	t.Parallel()
	t.Run("openai shape", func(t *testing.T) {
		t.Parallel()
		c := newClient(t, openaichat.OpenAI(), serveFixture(t, "models/openai.json", "application/json"))
		got, err := c.Models(t.Context())
		if err != nil || len(got) != 2 || got[0].ID != "gpt-example" || got[1].ID != "gpt-example-mini" {
			t.Fatalf("Models = %+v (%v)", got, err)
		}
		if got[0].Pricing != nil || got[0].Capabilities != (core.Capabilities{}) {
			t.Errorf("model reports %+v, want nothing beyond the ID", got[0])
		}
	})
	t.Run("models shape", func(t *testing.T) {
		t.Parallel()
		c := newClient(t, openaichat.Ollama(), serveFixture(t, "models/ollama.json", "application/json"))
		got, err := c.Models(t.Context())
		if err != nil || len(got) != 1 || got[0].ID != "llama-example:8b" || got[0].DisplayName != "" {
			t.Fatalf("Models = %+v (%v)", got, err)
		}
	})
	t.Run("max_model_len", func(t *testing.T) {
		t.Parallel()
		c := newClient(t, openaichat.VLLM(), serveFixture(t, "models/vllm.json", "application/json"))
		got, err := c.Models(t.Context())
		if err != nil || len(got) != 1 || got[0].ContextWindow == nil || *got[0].ContextWindow != 32768 {
			t.Fatalf("Models = %+v (%v)", got, err)
		}
	})
	t.Run("openrouter details", func(t *testing.T) {
		t.Parallel()
		c := newClient(t, openaichat.OpenRouter(), serveFixture(t, "models/openrouter.json", "application/json"))
		got, err := c.Models(t.Context())
		if err != nil || len(got) != 3 {
			t.Fatalf("Models = %+v (%v)", got, err)
		}
		a := got[0]
		wantPrice := core.Pricing{Currency: "USD", Input: "3", Output: "15", CacheRead: "0.3", CacheWrite: "3.75"}
		if a.DisplayName != "Vendor: Model A" || *a.ContextWindow != 200000 || *a.MaxOutput != 8192 || a.Pricing == nil || *a.Pricing != wantPrice {
			t.Errorf("model A = %+v pricing %+v, want price %+v", a, a.Pricing, wantPrice)
		}
		caps := a.Capabilities
		if caps.Tools != core.Yes || caps.Reasoning != core.Yes || caps.StructuredOutput != core.Yes || caps.Vision != core.Yes || caps.PDF != core.No {
			t.Errorf("capabilities = %+v", caps)
		}
		if got[1].Pricing == nil || got[1].Pricing.Input != "0" || got[1].Capabilities.Tools != core.No {
			t.Errorf("free model = %+v", got[1])
		}
		if got[2].Pricing != nil {
			t.Errorf("model with an unparsable price has pricing %+v, want none", got[2].Pricing)
		}
		// The price round-trips through core's exact cost arithmetic.
		cost, err := a.Pricing.Cost(core.Usage{Input: core.Int64(1000), Output: core.Int64(100)})
		if err != nil || cost.Amount != 45_000_000 {
			t.Errorf("cost = %+v (%v), want 0.0045 USD", cost, err)
		}
	})
	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		c := newClient(t, openaichat.OpenAI(), statusHandler(401, nil, `{"error":{"message":"no"}}`))
		if _, err := c.Models(t.Context()); !errors.Is(err, core.ErrAuthentication) {
			t.Errorf("error = %v, want authentication", err)
		}
		c = newClient(t, openaichat.OpenAI(), statusHandler(200, http.Header{}, "not json"))
		if _, err := c.Models(t.Context()); !errors.Is(err, core.ErrProtocol) {
			t.Errorf("error = %v, want protocol", err)
		}
	})
	t.Run("custom path", func(t *testing.T) {
		t.Parallel()
		var path string
		d := openaichat.Ollama()
		d.ModelsPath = "/custom/models"
		c := newClient(t, d, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path = r.URL.Path
			_, _ = w.Write([]byte(`{"data":[]}`))
		}))
		if got, err := c.Models(t.Context()); err != nil || len(got) != 0 || path != "/custom/models" {
			t.Errorf("Models = %v (%v) at %q", got, err, path)
		}
	})
}
