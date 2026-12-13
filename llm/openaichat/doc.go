// Package openaichat is a [core.Provider] for the OpenAI Chat Completions
// API and the many servers that copy it: OpenAI, DeepSeek, OpenRouter,
// xAI, Ollama, vLLM, LM Studio and others. It speaks raw HTTP with the
// standard library only; there is no vendor SDK.
//
// # Entry points
//
// [New] returns a [Client]. Pick the endpoint's quirks with a [Dialect]
// preset ([OpenAI], [DeepSeek], [OpenRouter], [XAI], [Ollama], [VLLM],
// [LMStudio]) through [WithDialect], and give it a key with [WithAPIKey] or
// [WithKeyFunc]. [Client.Generate] returns a complete [core.Response];
// [Client.Stream] yields [core.Event] values; [Client.Models] lists the
// models the endpoint serves.
//
// A [Dialect] captures what differs between endpoints: the token-limit
// field, how reasoning is requested ("reasoning_effort", DeepSeek's
// "thinking", OpenRouter's "reasoning" object) and replayed, which request
// fields the server accepts, and whether a key is required. Copy a preset
// and change a field for a server that is almost the same, or use the zero
// Dialect with [WithBaseURL] for a plain OpenAI-compatible server.
//
// # What is translated
//
// Text, images (URLs or data URLs), PDF documents (file content parts, for
// dialects with Documents set), tools and tool choice, tool calls and
// results, structured output (json_object and json_schema), sampling
// controls, stop sequences, reasoning settings, reasoning text in replies
// (from "reasoning_content" or "reasoning") and in history, usage with
// cache and reasoning breakdowns, rate-limit headers, and errors
// classified into [core.ErrorKind] values.
//
// # Nothing is lost silently
//
// A request feature the dialect cannot carry is recorded as a [core.Loss]
// on the response (and on the stream's start event). A [core.SeverityReject]
// loss fails the call with a [*core.LossError] unless
// [core.Request.AllowLosses] is set. Unknown fields stay in
// [core.Response.Raw] and in [core.Event.Raw]; a stream chunk with fields
// the adapter does not model also yields a [core.EventUnknown]. Fields the
// adapter does not model can be sent with [core.Request.Extra], for
// example OpenRouter's provider routing ([OpenRouterRouting]).
//
// # Usage and errors
//
// Usage categories the server did not report are nil, not zero. Chat
// Completions counts cached and reasoning tokens inside the input and
// output totals, so the usage flags InputIncludesCache and
// OutputIncludesReasoning are set. Failures are [*core.Error] values; the
// key never appears in them. An HTTP error the server answered is not
// Executed; a failure after the request was sent (a timeout, a broken
// stream) is, so nothing here retries it.
//
// # Zero values and concurrency
//
// A [Client] is immutable after [New] and safe for concurrent use. The
// package has no global state and logs only to a logger passed with
// [WithLogger]. Streams and idle time are bounded by the context you pass
// (there is no built-in idle timeout) and by [WithMaxEventSize].
package openaichat
