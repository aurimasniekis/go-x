package providers_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/providers"
)

func TestFromConfig(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		cfg      providers.Config
		wantName string
		wantURL  string
		wantAuth string
	}{
		{
			name:     "preset override",
			cfg:      providers.Config{Preset: "deepseek", BaseURL: "http://proxy.test/ds", Name: "ds-proxy"},
			wantName: "ds-proxy", wantURL: "http://proxy.test/ds/chat/completions", wantAuth: "Bearer k",
		},
		{
			name:     "compatible endpoint",
			cfg:      providers.Config{Name: "together", Kind: providers.KindOpenAIChat, BaseURL: "http://t.test/v1", Headers: map[string]string{"X-Org": "o"}},
			wantName: "together", wantURL: "http://t.test/v1/chat/completions", wantAuth: "Bearer k",
		},
		{
			name:     "compatible dialect",
			cfg:      providers.Config{Kind: providers.KindOpenAIChat, Dialect: "vllm", BaseURL: "http://v.test/v1"},
			wantName: "vllm", wantURL: "http://v.test/v1/chat/completions", wantAuth: "Bearer k",
		},
		{
			name:     "anthropic compatible",
			cfg:      providers.Config{Name: "corp", Kind: providers.KindAnthropic, BaseURL: "http://a.test"},
			wantName: "corp", wantURL: "http://a.test/v1/messages",
		},
		{
			name:     "responses compatible",
			cfg:      providers.Config{Name: "corp", Kind: providers.KindOpenAIResponses, BaseURL: "http://r.test/v1"},
			wantName: "corp", wantURL: "http://r.test/v1/responses", wantAuth: "Bearer k",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			p, err := providers.FromConfig(tc.cfg, providers.WithAPIKey("k"), providers.WithHTTPClient(rec.client()))
			if err != nil {
				t.Fatal(err)
			}
			if p.Name() != tc.wantName {
				t.Errorf("Name = %q, want %q", p.Name(), tc.wantName)
			}
			req := rec.call(t, p)
			if req.URL.String() != tc.wantURL {
				t.Errorf("URL = %s, want %s", req.URL, tc.wantURL)
			}
			if got := req.Header.Get("Authorization"); got != tc.wantAuth {
				t.Errorf("Authorization = %q, want %q", got, tc.wantAuth)
			}
			if tc.cfg.Headers["X-Org"] != "" && req.Header.Get("X-Org") != "o" {
				t.Errorf("X-Org = %q", req.Header.Get("X-Org"))
			}
		})
	}
}

func TestFromConfigKeyEnvFromConfig(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	cfg := providers.Config{Name: "x", Kind: providers.KindOpenAIChat, Dialect: "openai", KeyEnv: "MY_KEY"}
	p, err := providers.FromConfig(cfg, providers.WithKeyFromEnv(), providers.WithEnv(env(map[string]string{"MY_KEY": "s"})), providers.WithHTTPClient(rec.client()))
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.call(t, p).Header.Get("Authorization"); got != "Bearer s" {
		t.Errorf("Authorization = %q", got)
	}
}

func TestFromConfigErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  providers.Config
		want error
	}{
		{"zero", providers.Config{}, providers.ErrInvalidConfig},
		{"unknown kind", providers.Config{Kind: "grpc"}, providers.ErrInvalidConfig},
		{"unknown preset", providers.Config{Preset: "nope"}, providers.ErrUnknownProvider},
		{"unknown dialect", providers.Config{Kind: providers.KindOpenAIChat, Dialect: "nope", BaseURL: "http://x.test"}, providers.ErrUnknownProvider},
		{"jev kind", providers.Config{Kind: providers.KindJev}, providers.ErrNotChatProvider},
		{"gemini headers", providers.Config{Kind: providers.KindGemini, Headers: map[string]string{"A": "b"}}, providers.ErrInvalidConfig},
		{"openai-chat without url", providers.Config{Kind: providers.KindOpenAIChat}, nil},
		{"gemini bad url", providers.Config{Kind: providers.KindGemini, BaseURL: "::"}, providers.ErrInvalidConfig},
		{"anthropic bad url", providers.Config{Kind: providers.KindAnthropic, BaseURL: "ftp://x"}, providers.ErrInvalidConfig},
		{"responses bad url", providers.Config{Kind: providers.KindOpenAIResponses, BaseURL: "::bad"}, providers.ErrInvalidConfig},
		{"url without host", providers.Config{Kind: providers.KindAnthropic, BaseURL: "https://"}, providers.ErrInvalidConfig},
		{"gemini renamed", providers.Config{Preset: "gemini", Name: "custom"}, providers.ErrInvalidConfig},
		{"kind differs from preset", providers.Config{Preset: "deepseek", Kind: providers.KindAnthropic}, providers.ErrInvalidConfig},
		{"header name with space", providers.Config{Preset: "openai", Headers: map[string]string{"Bad Name": "x"}}, providers.ErrInvalidConfig},
		{"empty header name", providers.Config{Preset: "openai", Headers: map[string]string{"": "x"}}, providers.ErrInvalidConfig},
		{"header value with newline", providers.Config{Preset: "openai", Headers: map[string]string{"X-A": "a\r\nX-B: c"}}, providers.ErrInvalidConfig},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := providers.FromConfig(tc.cfg)
			if err == nil {
				t.Fatal("expected an error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestFromConfigKindIsCaseInsensitive(t *testing.T) {
	t.Parallel()
	p, err := providers.FromConfig(providers.Config{Name: "x", Kind: " Anthropic ", BaseURL: "http://a.test"})
	if err != nil || p.Name() != "x" {
		t.Fatalf("FromConfig = %v, %v", p, err)
	}
	if _, err := providers.FromConfig(providers.Config{Preset: "deepseek", Kind: "OpenAI-Chat"}); err != nil {
		t.Fatalf("same kind in other case rejected: %v", err)
	}
}

func TestFromConfigUnnamedErrorLabel(t *testing.T) {
	t.Parallel()
	_, err := providers.FromConfig(providers.Config{Kind: providers.KindOpenAIChat})
	if err == nil || !strings.Contains(err.Error(), "openai-chat") || strings.Contains(err.Error(), `""`) {
		t.Fatalf("err = %v, want the kind as label", err)
	}
}

func TestConfigJSONRoundTrip(t *testing.T) {
	t.Parallel()
	in := providers.Config{Preset: "openrouter", Headers: map[string]string{"X-Title": "app"}, KeyEnv: "K"}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"preset":"openrouter","headers":{"X-Title":"app"},"key_env":"K"}` {
		t.Errorf("json = %s", data)
	}
	var out providers.Config
	if err := json.Unmarshal(data, &out); err != nil || out.Preset != "openrouter" || out.Headers["X-Title"] != "app" {
		t.Errorf("out = %+v, %v", out, err)
	}
}

func TestPresetHeadersMergeIsolated(t *testing.T) {
	t.Parallel()
	cfg := providers.Config{Preset: "openrouter", Headers: map[string]string{"X-A": "1"}}
	if _, err := providers.FromConfig(cfg, providers.WithHeader("X-B", "2")); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Headers) != 1 {
		t.Errorf("FromConfig mutated the caller's headers: %v", cfg.Headers)
	}
}
