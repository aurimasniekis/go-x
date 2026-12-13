// Package anthropic is a [core.Provider] for the Anthropic Messages API
// (POST /v1/messages), written against raw HTTP with the standard library.
// It also serves Anthropic-compatible endpoints: point [WithBaseURL] at them
// and name the provider with [WithName].
//
// # Entry points
//
// [New] returns a [*Client] that implements [core.Provider] (Generate and
// Stream) and [core.ModelLister] (Models). Configure it with the With...
// options; the zero Client is not usable, so always create one with New. A
// Client is immutable after New and safe for concurrent use.
//
//	c := anthropic.New(anthropic.WithAPIKey(key))
//	resp, err := c.Generate(ctx, &core.Request{
//		Model:    "claude-opus-5-5",
//		Messages: []core.Message{core.User("Hello")},
//	})
//
// # What is translated
//
// System prompts, messages (consecutive messages of one role are merged,
// tool results go into user messages), text, images and documents (base64,
// URL or file ID), tool calls and results, tool choice, sampling controls,
// stop sequences, reasoning, structured output (output_config.format),
// prompt-cache breakpoints and metadata. Thinking blocks and their
// signatures, redacted thinking and any block type this package does not
// model (server tool use and results, for example) come back as
// [core.PartReasoning] and [core.PartSealed] parts with Family "anthropic"
// and replay byte for byte. See the guides for the details.
//
// Request features the API cannot carry are reported as [core.Loss] values
// on the response; a reject loss fails the call with [*core.LossError]
// unless [core.Request.AllowLosses] is set. Failures are [*core.Error]
// values. Nothing in this package retries: wrap a Client in a router for
// that.
//
// The API key is never printed by any formatting verb, never logged and is
// scrubbed from error messages.
package anthropic
