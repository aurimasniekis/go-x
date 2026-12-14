package providers

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Errors returned by this package. Match them with errors.Is.
var (
	// ErrUnknownProvider is returned, wrapped, by [Open] and [OpenJev] for a
	// name that is not a built-in preset, and by [FromConfig] for an unknown
	// Preset or Dialect.
	ErrUnknownProvider = errors.New("providers: unknown provider")
	// ErrInvalidRef is returned, wrapped, by [Parse] for a reference that is
	// not "provider:model".
	ErrInvalidRef = errors.New("providers: invalid provider:model reference")
	// ErrInvalidConfig is returned, wrapped, by [FromConfig] for a config
	// that cannot be built, such as a missing or unknown Kind or a header
	// on a kind that cannot carry one.
	ErrInvalidConfig = errors.New("providers: invalid config")
	// ErrInvalidOption is returned, wrapped, for an option with a bad value.
	ErrInvalidOption = errors.New("providers: invalid option")
	// ErrMissingKey is returned, wrapped, when [WithKeyFromEnv] is used and
	// the preset's environment variable is unset or empty.
	ErrMissingKey = errors.New("providers: missing API key")
	// ErrNotChatProvider is returned, wrapped, by [Open] and [FromConfig]
	// for a preset that is not a [core.Provider] (jev); use [OpenJev].
	ErrNotChatProvider = errors.New("providers: not a chat provider")
)

// Kind names the wire protocol of a provider.
type Kind string

// The kinds this package can build.
const (
	// KindAnthropic is the Anthropic Messages API (llm/anthropic).
	KindAnthropic Kind = "anthropic"
	// KindOpenAIChat is the Chat Completions API (llm/openaichat).
	KindOpenAIChat Kind = "openai-chat"
	// KindOpenAIResponses is the Responses API (llm/openairesponses).
	KindOpenAIResponses Kind = "openai-responses"
	// KindGemini is the Gemini generateContent API (llm/gemini).
	KindGemini Kind = "gemini"
	// KindJev is the Jev decision API (llm/jev). It is not a chat protocol:
	// build it with [OpenJev].
	KindJev Kind = "jev"
)

// Config describes a provider without any secret, so it can be loaded from
// YAML or JSON. Start from a built-in preset with Preset and override what
// differs, or fill in Kind and BaseURL for any compatible endpoint. The
// zero Config is not valid. A Config is plain data, safe to copy and share.
type Config struct {
	// Preset is the name of a built-in preset to start from (see [Names]).
	// Other non-empty fields override the preset's.
	Preset string `json:"preset,omitempty" yaml:"preset,omitempty"`
	// Name is the provider name reported by Provider.Name and in errors. It
	// defaults to the preset name.
	Name string `json:"name,omitempty" yaml:"name,omitempty"`
	// Kind is the wire protocol, case-insensitive. It is required unless
	// Preset sets it, and must match the preset's kind when both are given.
	Kind Kind `json:"kind,omitempty" yaml:"kind,omitempty"`
	// BaseURL is the API base URL. It defaults to the preset's, or to the
	// adapter's default for the kind (required for openai-chat without a
	// preset or dialect).
	BaseURL string `json:"base_url,omitempty" yaml:"base_url,omitempty"`
	// Headers are static headers sent with every request, for example
	// OpenRouter's "HTTP-Referer" and "X-Title". Gemini and Jev cannot
	// carry headers. Names are canonicalised, so "x-title" is "X-Title".
	Headers map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
	// KeyEnv is the name of the environment variable that holds the API
	// key, read only when [WithKeyFromEnv] is given.
	KeyEnv string `json:"key_env,omitempty" yaml:"key_env,omitempty"`
	// Dialect is the openai-chat dialect: "openai", "deepseek",
	// "openrouter", "xai", "ollama", "vllm" or "lmstudio". It is ignored by
	// other kinds.
	Dialect string `json:"dialect,omitempty" yaml:"dialect,omitempty"`
}

// builtin returns the built-in table, sorted by name. It builds a fresh
// slice per call so no package-level state is shared.
func builtin() []Config {
	return []Config{
		{Name: "anthropic", Kind: KindAnthropic, BaseURL: "https://api.anthropic.com", KeyEnv: "ANTHROPIC_API_KEY"},
		{Name: "deepseek", Kind: KindOpenAIChat, BaseURL: "https://api.deepseek.com", KeyEnv: "DEEPSEEK_API_KEY", Dialect: "deepseek"},
		{Name: "deepseek-anthropic", Kind: KindAnthropic, BaseURL: "https://api.deepseek.com/anthropic", KeyEnv: "DEEPSEEK_API_KEY"},
		{Name: "gemini", Kind: KindGemini, BaseURL: "https://generativelanguage.googleapis.com", KeyEnv: "GEMINI_API_KEY"},
		{Name: "jev", Kind: KindJev, BaseURL: "https://api.typesafe.ai", KeyEnv: "JEV_API_KEY"},
		{Name: "lmstudio", Kind: KindOpenAIChat, BaseURL: "http://localhost:1234/v1", Dialect: "lmstudio"},
		{Name: "ollama", Kind: KindOpenAIChat, BaseURL: "http://localhost:11434/v1", Dialect: "ollama"},
		{Name: "openai", Kind: KindOpenAIResponses, BaseURL: "https://api.openai.com/v1", KeyEnv: "OPENAI_API_KEY"},
		{Name: "openai-chat", Kind: KindOpenAIChat, BaseURL: "https://api.openai.com/v1", KeyEnv: "OPENAI_API_KEY", Dialect: "openai"},
		{Name: "openrouter", Kind: KindOpenAIChat, BaseURL: "https://openrouter.ai/api/v1", KeyEnv: "OPENROUTER_API_KEY", Dialect: "openrouter"},
		{Name: "vllm", Kind: KindOpenAIChat, BaseURL: "http://localhost:8000/v1", Dialect: "vllm"},
		{Name: "xai", Kind: KindOpenAIChat, BaseURL: "https://api.x.ai/v1", KeyEnv: "XAI_API_KEY", Dialect: "xai"},
	}
}

// Presets returns a copy of every built-in preset as a [Config], sorted by
// name, jev included. Changing the result does not affect the package.
func Presets() []Config {
	return builtin()
}

// Names returns the names [Open] accepts, sorted. It leaves out jev, which
// is not a chat provider; see [OpenJev].
func Names() []string {
	var out []string
	for _, p := range builtin() {
		if p.Kind != KindJev {
			out = append(out, p.Name)
		}
	}
	return out
}

// Lookup returns a copy of the built-in preset called name (case-insensitive)
// and whether it exists.
func Lookup(name string) (Config, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	ps := builtin()
	i := slices.IndexFunc(ps, func(p Config) bool { return p.Name == name })
	if i < 0 {
		return Config{}, false
	}
	return ps[i], true
}

func (c Config) clone() Config {
	c.Headers = mergeHeaders(nil, c.Headers)
	return c
}

// mergeHeaders copies src over dst with canonical header names, so "x-title"
// and "X-Title" are the same header and the later source wins. It returns nil
// when both are empty.
func mergeHeaders(dst, src map[string]string) map[string]string {
	if len(dst) == 0 && len(src) == 0 {
		return nil
	}
	out := make(map[string]string, len(dst)+len(src))
	for _, m := range []map[string]string{dst, src} {
		for k, v := range m {
			out[http.CanonicalHeaderKey(k)] = v
		}
	}
	return out
}

// resolve merges the preset named by c.Preset under c's own fields and
// normalises Kind and header names.
func (c Config) resolve() (Config, error) {
	c.Kind = Kind(strings.ToLower(strings.TrimSpace(string(c.Kind))))
	if c.Preset == "" {
		return c.clone(), nil
	}
	base, ok := Lookup(c.Preset)
	if !ok {
		return Config{}, fmt.Errorf("%w: preset %q (known: %s)", ErrUnknownProvider, c.Preset, strings.Join(allNames(), ", "))
	}
	if c.Kind != "" && c.Kind != base.Kind {
		return Config{}, fmt.Errorf("%w: preset %q is a %s provider and its URL and dialect do not fit kind %q; set Kind without Preset", ErrInvalidConfig, base.Name, base.Kind, c.Kind)
	}
	if c.Name == "" {
		c.Name = base.Name
	}
	c.Kind = base.Kind
	if c.BaseURL == "" {
		c.BaseURL = base.BaseURL
	}
	if c.KeyEnv == "" {
		c.KeyEnv = base.KeyEnv
	}
	if c.Dialect == "" {
		c.Dialect = base.Dialect
	}
	c.Headers = mergeHeaders(base.Headers, c.Headers)
	return c, nil
}

// label names the config in error messages.
func (c Config) label() string {
	switch {
	case c.Name != "":
		return c.Name
	case c.Kind != "":
		return string(c.Kind)
	}
	return "config"
}

// validate checks what the adapters would only report at the first request.
func (c Config) validate() error {
	if c.BaseURL != "" {
		u, err := url.Parse(c.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%w: base URL %q of %s is not an absolute http or https URL", ErrInvalidConfig, c.BaseURL, c.label())
		}
	}
	for k, v := range c.Headers {
		if !validHeaderName(k) || strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("%w: invalid header %q of %s", ErrInvalidConfig, k, c.label())
		}
	}
	if c.Kind == KindGemini {
		if len(c.Headers) > 0 {
			return fmt.Errorf("%w: the gemini kind cannot carry headers", ErrInvalidConfig)
		}
		if c.Name != "" && c.Name != "gemini" {
			return fmt.Errorf("%w: the gemini kind is always named \"gemini\", not %q", ErrInvalidConfig, c.Name)
		}
	}
	if c.Kind == KindJev && len(c.Headers) > 0 {
		return fmt.Errorf("%w: the jev kind cannot carry headers", ErrInvalidConfig)
	}
	return nil
}

func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r > 0x7e || r <= 0x20 || strings.ContainsRune("\"(),/:;<=>?@[\\]{}", r) {
			return false
		}
	}
	return true
}

func allNames() []string {
	ps := builtin()
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Name
	}
	return out
}

// Parse splits a "provider:model" reference at the first colon, so model
// names that contain colons ("ollama:llama3:8b", "openrouter:vendor/m:free")
// stay whole. The provider is lower-cased and trimmed; it is not checked
// against the presets, because applications may name their own configs. It
// returns [ErrInvalidRef], wrapped, when either side is empty or the colon is
// missing.
func Parse(ref string) (provider, model string, err error) {
	provider, model, ok := strings.Cut(strings.TrimSpace(ref), ":")
	provider = strings.ToLower(strings.TrimSpace(provider))
	model = strings.TrimSpace(model)
	switch {
	case !ok:
		return "", "", fmt.Errorf("%w: %q has no colon, want provider:model", ErrInvalidRef, ref)
	case provider == "":
		return "", "", fmt.Errorf("%w: %q has an empty provider", ErrInvalidRef, ref)
	case model == "":
		return "", "", fmt.Errorf("%w: %q has an empty model", ErrInvalidRef, ref)
	}
	return provider, model, nil
}
