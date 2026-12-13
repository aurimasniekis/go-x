// Package core is the provider-neutral vocabulary for talking to large
// language models. It defines the types every provider module speaks and
// contains no network code, so it stays standard-library only.
//
// # Overview
//
//   - [Request], [Message] and [Part] describe a call: text, images,
//     documents, tool calls and results, reasoning, sealed provider state.
//   - [Provider] is the interface a provider module implements: Generate
//     for a complete [Response], Stream for an [iter.Seq2] of [Event]
//     values. [Collect] folds a stream into a response.
//   - [Usage], [Pricing] and [Cost] account tokens and money exactly:
//     usage categories the provider did not report are nil (not zero) and
//     cost is an integer count of 1e-10 currency units.
//   - [Error] classifies failures by [ErrorKind] with errors.Is sentinels
//     such as [ErrRateLimited]; [Loss] and [LossError] report request
//     features a provider could not carry.
//   - [Requirements] and [Capabilities] describe what a request needs and
//     what a model offers, so routers can filter candidates.
//
// Subpackages: core/sse reads Server-Sent Events for adapter authors, and
// core/coretest provides a scriptable fake [Provider] and a conformance
// suite every adapter runs against its own fake server.
//
// # Zero values and concurrency
//
// All types are plain data and usable at their zero value where that makes
// sense (a zero [Capabilities] knows nothing; a zero [Usage] reports
// nothing). Values are not safe for concurrent mutation; a [Request] or
// [Response] shared between goroutines must be treated as read-only.
// [Provider] implementations are safe for concurrent use.
//
// # Nothing is lost silently
//
// Unknown response fields are kept in [Response.Raw] and unknown stream
// events become [EventUnknown]; request features a provider cannot carry
// become [Loss] values, and rejecting ones fail the call with a
// [*LossError] unless [Request.AllowLosses] is set. [Request.Extra] sends
// provider-specific body fields as they are.
package core
