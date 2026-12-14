package providers_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/providers"
)

func TestOpenPresets(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		wantHost   string
		wantPath   string
		wantHeader string // header carrying the key
		wantValue  string // expected header value for key "k1"
	}{
		{"anthropic", "api.anthropic.com", "/v1/messages", "X-Api-Key", "k1"},
		{"deepseek-anthropic", "api.deepseek.com", "/anthropic/v1/messages", "X-Api-Key", "k1"},
		{"openai", "api.openai.com", "/v1/responses", "Authorization", "Bearer k1"},
		{"openai-chat", "api.openai.com", "/v1/chat/completions", "Authorization", "Bearer k1"},
		{"deepseek", "api.deepseek.com", "/chat/completions", "Authorization", "Bearer k1"},
		{"openrouter", "openrouter.ai", "/api/v1/chat/completions", "Authorization", "Bearer k1"},
		{"xai", "api.x.ai", "/v1/chat/completions", "Authorization", "Bearer k1"},
		{"ollama", "localhost:11434", "/v1/chat/completions", "Authorization", "Bearer k1"},
		{"vllm", "localhost:8000", "/v1/chat/completions", "Authorization", "Bearer k1"},
		{"lmstudio", "localhost:1234", "/v1/chat/completions", "Authorization", "Bearer k1"},
		{"gemini", "generativelanguage.googleapis.com", "/v1beta/models/m:generateContent", "X-Goog-Api-Key", "k1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			p, err := providers.Open(tc.name, providers.WithAPIKey("k1"), providers.WithHTTPClient(rec.client()))
			if err != nil {
				t.Fatal(err)
			}
			if p.Name() != tc.name {
				t.Errorf("Name = %q, want %q", p.Name(), tc.name)
			}
			req := rec.call(t, p)
			if req.URL.Host != tc.wantHost || req.URL.Path != tc.wantPath {
				t.Errorf("URL = %s%s, want %s%s", req.URL.Host, req.URL.Path, tc.wantHost, tc.wantPath)
			}
			if got := req.Header.Get(tc.wantHeader); got != tc.wantValue {
				t.Errorf("%s = %q, want %q", tc.wantHeader, got, tc.wantValue)
			}
		})
	}
}

func TestOpenNamesAreAllOpenable(t *testing.T) {
	t.Parallel()
	for _, n := range providers.Names() {
		p, err := providers.Open(n)
		if err != nil {
			t.Errorf("Open(%q): %v", n, err)
			continue
		}
		if p.Name() != n {
			t.Errorf("Open(%q).Name() = %q", n, p.Name())
		}
	}
	if slices.Contains(providers.Names(), "jev") {
		t.Error("Names lists jev, which is not a chat provider")
	}
	if !slices.IsSorted(providers.Names()) {
		t.Error("Names is not sorted")
	}
}

func TestOpenErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		do   func() error
		want error
	}{
		{"unknown", func() error { _, err := providers.Open("nope"); return err }, providers.ErrUnknownProvider},
		{"jev", func() error { _, err := providers.Open("jev"); return err }, providers.ErrNotChatProvider},
		{"nil http client", func() error { _, err := providers.Open("openai", providers.WithHTTPClient(nil)); return err }, providers.ErrInvalidOption},
		{"nil key func", func() error { _, err := providers.Open("openai", providers.WithKeyFunc(nil)); return err }, providers.ErrInvalidOption},
		{"nil env", func() error { _, err := providers.Open("openai", providers.WithEnv(nil)); return err }, providers.ErrInvalidOption},
		{"nil logger", func() error { _, err := providers.Open("openai", providers.WithLogger(nil)); return err }, providers.ErrInvalidOption},
		{"empty header", func() error { _, err := providers.Open("openai", providers.WithHeader("", "x")); return err }, providers.ErrInvalidOption},
		{"gemini header", func() error { _, err := providers.Open("gemini", providers.WithHeader("X-A", "b")); return err }, providers.ErrInvalidConfig},
		{"bad base url", func() error { _, err := providers.Open("deepseek", providers.WithBaseURL("ftp://x")); return err }, nil},
		{"missing env key", func() error {
			_, err := providers.Open("openai", providers.WithKeyFromEnv(), providers.WithEnv(env(nil)))
			return err
		}, providers.ErrMissingKey},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.do()
			if err == nil {
				t.Fatal("expected an error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestKeySources(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []providers.Option
		want string // Authorization header; "" = none
	}{
		{"static", []providers.Option{providers.WithAPIKey("a")}, "Bearer a"},
		{"env", []providers.Option{providers.WithKeyFromEnv(), providers.WithEnv(env(map[string]string{"OPENAI_API_KEY": "e"}))}, "Bearer e"},
		{"static beats env", []providers.Option{providers.WithAPIKey("a"), providers.WithKeyFromEnv(), providers.WithEnv(env(map[string]string{"OPENAI_API_KEY": "e"}))}, "Bearer a"},
		{"func beats static", []providers.Option{providers.WithAPIKey("a"), providers.WithKeyFunc(keyFunc("f"))}, "Bearer f"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			p, err := providers.Open("openai-chat", append(tc.opts, providers.WithHTTPClient(rec.client()))...)
			if err != nil {
				t.Fatal(err)
			}
			if got := rec.call(t, p).Header.Get("Authorization"); got != tc.want {
				t.Errorf("Authorization = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestKeylessLocalPresetWithEnvOption(t *testing.T) {
	t.Parallel()
	// ollama names no key variable, so WithKeyFromEnv is a no-op, not an error,
	// and no credential is sent.
	rec := &recorder{}
	p, err := providers.Open("ollama", providers.WithKeyFromEnv(), providers.WithEnv(env(nil)), providers.WithHTTPClient(rec.client()))
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.call(t, p).Header.Get("Authorization"); got != "" {
		t.Errorf("Authorization = %q, want none", got)
	}
}

func TestOverrides(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	p, err := providers.Open("openrouter",
		providers.WithBaseURL("http://gateway.test/v9"),
		providers.WithHeader("X-Title", "app"),
		providers.WithAPIKey("k"),
		providers.WithHTTPClient(rec.client()))
	if err != nil {
		t.Fatal(err)
	}
	req := rec.call(t, p)
	if req.URL.String() != "http://gateway.test/v9/chat/completions" {
		t.Errorf("URL = %s", req.URL)
	}
	if req.Header.Get("X-Title") != "app" {
		t.Errorf("X-Title = %q", req.Header.Get("X-Title"))
	}
}

func TestAuthFailureIsCoreError(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	p, _ := providers.Open("anthropic", providers.WithHTTPClient(rec.client()))
	_, err := p.Generate(t.Context(), &core.Request{Model: "m", Messages: []core.Message{core.User("x")}})
	if !errors.Is(err, core.ErrAuthentication) {
		t.Fatalf("err = %v, want core.ErrAuthentication", err)
	}
}

func TestPresetsAreCopies(t *testing.T) {
	t.Parallel()
	ps := providers.Presets()
	ps[0].Name = "changed"
	ps[0].Headers = map[string]string{"X": "y"}
	if again := providers.Presets(); again[0].Name == "changed" || again[0].Headers != nil {
		t.Error("Presets shares state between calls")
	}
	c, ok := providers.Lookup(" DeepSeek ")
	if !ok || c.Name != "deepseek" || c.Kind != providers.KindOpenAIChat || c.KeyEnv != "DEEPSEEK_API_KEY" {
		t.Errorf("Lookup = %+v, %v", c, ok)
	}
	if _, ok := providers.Lookup("nope"); ok {
		t.Error("Lookup found nope")
	}
}

func TestParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		ref, provider, model string
		bad                  bool
	}{
		{ref: "deepseek:deepseek-chat", provider: "deepseek", model: "deepseek-chat"},
		{ref: " OpenAI : gpt-x ", provider: "openai", model: "gpt-x"},
		{ref: "ollama:llama3:8b", provider: "ollama", model: "llama3:8b"},
		{ref: "openrouter:vendor/model:free", provider: "openrouter", model: "vendor/model:free"},
		{ref: "", bad: true},
		{ref: "deepseek", bad: true},
		{ref: ":model", bad: true},
		{ref: "deepseek:", bad: true},
		{ref: "deepseek:  ", bad: true},
	}
	for _, tc := range tests {
		t.Run(tc.ref, func(t *testing.T) {
			t.Parallel()
			p, m, err := providers.Parse(tc.ref)
			if tc.bad {
				if !errors.Is(err, providers.ErrInvalidRef) {
					t.Fatalf("err = %v, want ErrInvalidRef", err)
				}
				return
			}
			if err != nil || p != tc.provider || m != tc.model {
				t.Errorf("Parse = %q, %q, %v", p, m, err)
			}
		})
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"a:b", "", ":", "x:y:z", " : "} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, ref string) {
		p, m, err := providers.Parse(ref)
		if err != nil {
			if !errors.Is(err, providers.ErrInvalidRef) {
				t.Fatalf("unexpected error type: %v", err)
			}
			return
		}
		if p == "" || m == "" {
			t.Fatalf("Parse(%q) = %q, %q without error", ref, p, m)
		}
	})
}

func TestDialectsOnTheWire(t *testing.T) {
	t.Parallel()
	tests := []struct {
		preset string
		want   string
		not    string
	}{
		{"openai-chat", `"max_completion_tokens":7`, `"max_tokens"`},
		{"deepseek", `"max_tokens":7`, `"max_completion_tokens"`},
		{"openrouter", `"max_tokens":7`, `"max_completion_tokens"`},
		{"xai", `"max_completion_tokens":7`, `"max_tokens"`},
		{"ollama", `"max_tokens":7`, `"max_completion_tokens"`},
		{"vllm", `"max_tokens":7`, `"max_completion_tokens"`},
		{"lmstudio", `"max_tokens":7`, `"max_completion_tokens"`},
	}
	for _, tc := range tests {
		t.Run(tc.preset, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			p, err := providers.Open(tc.preset, providers.WithAPIKey("k"), providers.WithHTTPClient(rec.client()))
			if err != nil {
				t.Fatal(err)
			}
			n := 7
			_, _ = p.Generate(t.Context(), &core.Request{Model: "m", MaxOutputTokens: &n, Messages: []core.Message{core.User("hi")}})
			body := rec.lastBody()
			if !strings.Contains(body, tc.want) || strings.Contains(body, tc.not) {
				t.Errorf("body = %s, want %s and not %s", body, tc.want, tc.not)
			}
		})
	}
}

func TestHeaderOptionBeatsConfigCaseInsensitively(t *testing.T) {
	t.Parallel()
	for _, preset := range []string{"openrouter", "anthropic", "openai"} {
		t.Run(preset, func(t *testing.T) {
			t.Parallel()
			for range 50 { // map order is random: repeat
				rec := &recorder{}
				p, err := providers.FromConfig(providers.Config{Preset: preset, Headers: map[string]string{"X-Title": "cfg"}},
					providers.WithHeader("x-title", "opt"), providers.WithAPIKey("k"), providers.WithHTTPClient(rec.client()))
				if err != nil {
					t.Fatal(err)
				}
				if got := rec.call(t, p).Header.Get("X-Title"); got != "opt" {
					t.Fatalf("X-Title = %q, want opt", got)
				}
			}
		})
	}
}
