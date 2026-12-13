// Package gemini is a Gemini API adapter for [core.Provider] (module
// llm/core). It speaks raw HTTP to generateContent and
// streamGenerateContent, with no vendor SDK and only the standard library
// besides llm/core.
//
// # Entry points
//
// [New] returns a [Client] that implements [core.Provider] (Generate and
// Stream) and [core.ModelLister] (Models). Authenticate with [WithAPIKey],
// [WithKeyFunc] (a key per request, for rotation) or [WithBearerTokenFunc]
// (an OAuth 2.0 token, the hook for Google credentials).
//
// # What is carried
//
// System instructions, multi-turn history, images and documents (inline
// bytes, URLs or file IDs), function tools with JSON Schema, provider-hosted
// tools through [core.Tool.Raw], tool choice, sampling controls, JSON and
// JSON Schema output, and reasoning: [core.ReasoningConfig] becomes a
// thinking budget, thought summaries come back as reasoning parts and
// thought signatures as sealed parts ([Family], [SealedThoughtSignature]),
// which are attached to their part again when the history is sent back.
// Gemini sends no tool call IDs, so the adapter makes stable ones.
//
// Request features the API cannot carry exactly are reported as
// [core.Loss] values on the response (or fail the call with a
// [*core.LossError] for a reject-severity loss, unless
// [core.Request.AllowLosses] is set). Nothing is dropped silently: unknown
// response fields stay in [core.Response.Raw], unknown stream parts become
// [core.EventUnknown], and [core.Request.Extra] sends any other top-level
// body field.
//
// Failures are [*core.Error] values with a Kind to branch on, the HTTP
// status, the API's own status as Type, Retry-After (or the API's retry
// delay) and Executed for ambiguous failures. Credentials are scrubbed from
// error text.
//
// # Zero values and concurrency
//
// A [Client] is immutable after [New] and safe for concurrent use. The zero
// Client works with the documented defaults and sends no credentials.
//
// Not in this module: Vertex AI, embeddings, image generation, batch, the
// Live API and token counting.
package gemini

import "github.com/aurimasniekis/go-x/llm/core"

var _ core.Provider = (*Client)(nil)
