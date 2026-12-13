package openaichat

import "strings"

// ReasoningStyle says how a [Dialect] writes a [core.ReasoningConfig] into
// a request.
type ReasoningStyle string

// The reasoning styles.
const (
	// ReasoningNone sends no reasoning field. A request that asks for
	// reasoning gets a [core.SeverityDrop] loss. It is the zero value.
	ReasoningNone ReasoningStyle = ""
	// ReasoningOpenAIEffort writes "reasoning_effort": the effort name,
	// or "none" when reasoning is disabled. An explicit token budget is
	// mapped to the nearest effort and reported as an approximation.
	ReasoningOpenAIEffort ReasoningStyle = "openai_effort"
	// ReasoningDeepSeekThinking writes "thinking": {"type": "enabled" or
	// "disabled"} and, for an effort, "reasoning_effort" as "low",
	// "high" or "max".
	ReasoningDeepSeekThinking ReasoningStyle = "deepseek_thinking"
	// ReasoningOpenRouter writes the "reasoning" object: {"effort": ...},
	// {"max_tokens": ...} for a budget, or {"enabled": ...}.
	ReasoningOpenRouter ReasoningStyle = "openrouter"
)

// Dialect captures how one OpenAI-compatible endpoint differs from the
// OpenAI API: the token-limit field, the reasoning knob, which request
// fields it accepts, and whether it needs a key. Start from a preset such
// as [OpenAI] or [DeepSeek] and change fields as needed; a Dialect is a
// plain value and safe to copy.
//
// The zero Dialect is the plainest OpenAI-compatible server: it sends
// max_completion_tokens, no reasoning field, no OpenAI-only fields, needs
// no key and has no base URL, so [WithBaseURL] is required with it.
type Dialect struct {
	// Name is the provider name reported by [Client.Name] and in errors.
	// Empty means "openaichat".
	Name string
	// BaseURL is the default base URL, without a trailing slash, such as
	// "https://api.openai.com/v1". [WithBaseURL] overrides it.
	BaseURL string
	// LegacyMaxTokens sends the output limit as "max_tokens" instead of
	// "max_completion_tokens". Most servers other than OpenAI itself
	// expect it.
	LegacyMaxTokens bool
	// Reasoning is how reasoning settings are written.
	Reasoning ReasoningStyle
	// ReasoningHistoryField is the assistant-message field in which
	// earlier reasoning text is sent back, such as "reasoning_content"
	// (DeepSeek) or "reasoning". Empty drops reasoning from history.
	// Responses are always read from either field.
	ReasoningHistoryField string
	// ModelsPath is the path of the model listing under the base URL.
	// Empty means "/models".
	ModelsPath string
	// RequireKey makes a call without an API key fail before any network
	// traffic.
	RequireKey bool
	// DeveloperRole sends [core.RoleDeveloper] messages with the
	// "developer" role; without it they are sent as "system".
	DeveloperRole bool
	// JSONSchema says the server accepts the json_schema response format.
	// Without it a schema request is a [core.SeverityReject] loss and,
	// when losses are allowed, falls back to json_object.
	JSONSchema bool
	// Documents says the server accepts PDF documents as file content
	// parts. Without it a document is a [core.SeverityReject] loss.
	Documents bool
	// TopK sends "top_k"; without it a TopK setting is dropped with a
	// loss.
	TopK bool
	// PromptCacheKey sends "prompt_cache_key" for [core.Request.CacheKey].
	PromptCacheKey bool
	// ServiceTier sends "service_tier" for [core.Request.ServiceTier].
	ServiceTier bool
	// Metadata sends "metadata" for [core.Request.Metadata].
	Metadata bool
	// NoStreamUsage stops the adapter asking for usage in streams
	// ("stream_options": {"include_usage": true}), for servers that
	// reject the field.
	NoStreamUsage bool
}

func (d Dialect) name() string {
	if d.Name == "" {
		return "openaichat"
	}
	return d.Name
}

func (d Dialect) modelsPath() string {
	if d.ModelsPath == "" {
		return "/models"
	}
	return d.ModelsPath
}

// OpenAI returns the dialect of the OpenAI API: effort-style reasoning,
// the developer role, JSON schemas, PDF input, prompt cache keys, service
// tiers and metadata. A key is required.
func OpenAI() Dialect {
	return Dialect{
		Name: "openai", BaseURL: "https://api.openai.com/v1",
		Reasoning: ReasoningOpenAIEffort, RequireKey: true, DeveloperRole: true,
		JSONSchema: true, Documents: true, PromptCacheKey: true, ServiceTier: true, Metadata: true,
	}
}

// DeepSeek returns the dialect of the DeepSeek API: max_tokens, thinking
// mode, reasoning replayed as "reasoning_content" and no JSON schemas
// (only json_object). A key is required.
func DeepSeek() Dialect {
	return Dialect{
		Name: "deepseek", BaseURL: "https://api.deepseek.com",
		LegacyMaxTokens: true, Reasoning: ReasoningDeepSeekThinking,
		ReasoningHistoryField: "reasoning_content", RequireKey: true,
	}
}

// OpenRouter returns the dialect of OpenRouter: max_tokens, the reasoning
// object, reasoning replayed as "reasoning", top_k, JSON schemas and PDF
// input. A key is required. Send its provider-routing object with
// [OpenRouterRouting], and its attribution headers with [WithHeaders].
func OpenRouter() Dialect {
	return Dialect{
		Name: "openrouter", BaseURL: "https://openrouter.ai/api/v1",
		LegacyMaxTokens: true, Reasoning: ReasoningOpenRouter, ReasoningHistoryField: "reasoning",
		RequireKey: true, JSONSchema: true, Documents: true, TopK: true,
	}
}

// XAI returns the dialect of the xAI API: effort-style reasoning and JSON
// schemas. A key is required.
func XAI() Dialect {
	return Dialect{
		Name: "xai", BaseURL: "https://api.x.ai/v1",
		Reasoning: ReasoningOpenAIEffort, RequireKey: true, JSONSchema: true,
	}
}

// Ollama returns the dialect of a local Ollama server's OpenAI-compatible
// endpoint: max_tokens, effort-style reasoning replayed as "reasoning" and
// JSON schemas. No key is needed.
func Ollama() Dialect {
	return Dialect{
		Name: "ollama", BaseURL: "http://localhost:11434/v1",
		LegacyMaxTokens: true, Reasoning: ReasoningOpenAIEffort,
		ReasoningHistoryField: "reasoning", JSONSchema: true,
	}
}

// VLLM returns the dialect of a vLLM server: max_tokens, effort-style
// reasoning replayed as "reasoning", top_k and JSON schemas. No key is
// needed unless the server was started with one (then use [WithAPIKey]).
func VLLM() Dialect {
	return Dialect{
		Name: "vllm", BaseURL: "http://localhost:8000/v1",
		LegacyMaxTokens: true, Reasoning: ReasoningOpenAIEffort,
		ReasoningHistoryField: "reasoning", JSONSchema: true, TopK: true,
	}
}

// LMStudio returns the dialect of LM Studio's local server: max_tokens and
// JSON schemas, no reasoning field. No key is needed.
func LMStudio() Dialect {
	return Dialect{
		Name: "lmstudio", BaseURL: "http://localhost:1234/v1",
		LegacyMaxTokens: true, JSONSchema: true,
	}
}

// DialectByName returns the preset called name (case-insensitive):
// "openai", "deepseek", "openrouter", "xai", "ollama", "vllm" or
// "lmstudio". It reports false for any other name. It lets applications
// choose a dialect from configuration.
func DialectByName(name string) (Dialect, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "openai":
		return OpenAI(), true
	case "deepseek":
		return DeepSeek(), true
	case "openrouter":
		return OpenRouter(), true
	case "xai":
		return XAI(), true
	case "ollama":
		return Ollama(), true
	case "vllm":
		return VLLM(), true
	case "lmstudio":
		return LMStudio(), true
	}
	return Dialect{}, false
}
