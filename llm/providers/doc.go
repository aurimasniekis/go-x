// Package providers opens any supported LLM provider by name or from a
// small serialisable config, so applications have one generic client entry
// point instead of one constructor per vendor.
//
// # Overview
//
// The adapters of the llm family speak wire protocols (Anthropic Messages,
// OpenAI Chat Completions, OpenAI Responses, Gemini). A provider such as
// DeepSeek or OpenRouter is a preset of one protocol: a base URL, the
// environment variable that holds its key, and a dialect. This package holds
// those presets:
//
//   - [Open] builds a [core.Provider] from a preset name such as "deepseek";
//   - [Parse] splits a "provider:model" reference such as
//     "deepseek:deepseek-chat";
//   - [Config] is a serialisable description of a provider (for YAML or
//     JSON files) that never holds a secret; [FromConfig] builds it;
//   - [Names], [Presets] and [Lookup] list what is built in;
//   - [OpenJev] opens the Jev decision client, which is a preset too but not
//     a chat provider (see [github.com/aurimasniekis/go-x/llm/jev]).
//
// The built-in presets are anthropic, deepseek-anthropic, gemini, openai
// (Responses API), openai-chat, deepseek, openrouter, xai, ollama, vllm and
// lmstudio, plus jev. No price or capability table is shipped; declare those
// on the router that wraps the providers.
//
// # Keys
//
// Keys never live in a [Config]. Pass [WithAPIKey], [WithKeyFunc] (rotation,
// vaults) or [WithKeyFromEnv], which reads the variable the preset names
// (OPENAI_API_KEY, ANTHROPIC_API_KEY, GEMINI_API_KEY, DEEPSEEK_API_KEY,
// OPENROUTER_API_KEY, XAI_API_KEY, JEV_API_KEY). Without any key option no
// credential is sent, which suits local servers and authenticating
// gateways.
//
// # Concurrency
//
// Everything in this package is safe for concurrent use: [Config] and
// [Option] values are plain data and functions, and the returned providers
// are safe for concurrent use as the adapters document. Nothing is stored
// in package-level state.
package providers
