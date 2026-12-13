// Package openairesponses is a [core.Provider] for the OpenAI Responses
// API (POST /responses) and for servers that speak it. It talks plain HTTP
// with the standard library: no vendor SDK.
//
// # Entry points
//
// [New] returns a [Client]; [Client.Generate] makes a non-streaming call,
// [Client.Stream] a streaming one, and [Client.Models] lists models. All
// requests and replies use the provider-neutral types of llm/core, so code
// written against [core.Provider] works with any adapter.
//
//	c := openairesponses.New(openairesponses.WithAPIKey(key))
//	resp, err := c.Generate(ctx, &core.Request{
//		Model:    "some-model",
//		Messages: []core.Message{core.User("Hello")},
//	})
//
// # What is mapped
//
//   - [core.Request.System] becomes "instructions"; messages become input
//     items; images and documents become input_image and input_file items.
//   - Function tools, tool choice and parallel tool calls map directly;
//     [core.ToolBuiltin] tools are sent as their Raw definition.
//   - [core.ResponseFormat] becomes "text.format"; [core.ReasoningConfig]
//     becomes "reasoning" (effort and summary) and "include".
//   - Reasoning items and hosted-tool items (web search, code interpreter,
//     anything newer) come back as [core.PartSealed] parts of [Family]
//     holding the whole item, and are replayed byte for byte on the next
//     call. Reasoning summaries are also returned as [core.PartReasoning].
//   - Usage reports cached input tokens and reasoning tokens as reported;
//     what the server leaves out stays nil. Input includes cached tokens
//     and output includes reasoning tokens.
//   - What the API cannot carry becomes a [core.Loss]: stop sequences are
//     a reject loss; top_k, seed and dropped parts are drop losses; a token
//     budget is approximated as an effort.
//
// # Stateless mode
//
// By default the client sends "store": false and asks for encrypted
// reasoning content, so a conversation lives entirely in the history the
// caller sends. See [WithStateless] for the stateful alternative.
//
// # Errors
//
// Failures are [*core.Error] values: HTTP statuses are classified with
// [core.KindForStatus] and refined by the API's error code (context length,
// quota, content filter); Retry-After is parsed; keys are scrubbed from
// every message. A failure after the request was accepted (a failed
// response, a broken stream, a timeout) has Executed set. The client never
// retries.
//
// # Concurrency and zero values
//
// A [Client] is immutable after [New] and safe for concurrent use. The
// zero Client is not usable; New with no options is (it needs only a base
// URL and key to reach the real API, and sends no Authorization header
// without a key). Options are described on each With function. Nothing in
// this package reads the environment or keeps global state.
package openairesponses

import "github.com/aurimasniekis/go-x/llm/core"

var (
	_ core.Provider    = (*Client)(nil)
	_ core.ModelLister = (*Client)(nil)
)
