// Package jev is a typed client for Jev, TypeSafe AI's System One decision
// model.
//
// Jev is not a chat model. You give it a state (a string, a JSON object or
// an array of strings) and typed questions; it answers each question with a
// probability distribution and, for the official API, a derived choice,
// score and confidence. Questions are answered independently and in
// parallel against the same state, so ask several narrow questions in one
// call and combine the answers in code. This package speaks the vendor's
// public HTTP API (POST /v1/systemone and GET /v1/models) directly, with
// the standard library only, and is separate from the chat
// [core.Provider] interface: Jev has no messages, tools or generated text.
//
// # Overview
//
//   - [New] creates a [Client]; [Client.Decide] sends a [State] and
//     questions and returns a [Result]; [Client.Models] lists the models.
//   - [Noul], [Choice] and [Score] build questions. [Choice] is generic over
//     a string-based type, so the answer comes back as your own enum
//     constants. Keep the question value and call its Answer method on the
//     [Result] to read a typed [NoulAnswer], [ChoiceAnswer] or
//     [ScoreAnswer], each with its probabilities and (for choice and score)
//     confidence.
//   - [Text], [Lines] and [Object] build the state.
//   - Failures are [*core.Error] values of the llm/core module, matched with
//     errors.Is against core.ErrRateLimited, core.ErrAuthentication,
//     core.ErrContextLength and the other sentinels; a rejected request
//     carries a [*ValidationError]. [Result.Usage] is a [core.Usage] and
//     [Result.Cost] prices it with a [core.Pricing] the caller supplies.
//   - The jevtest subpackage is a fake server for tests.
//
// # Retries
//
// Rate limits (429), overload (529, 503), server errors and refused
// connections are retried with backoff, up to three attempts, honoring
// Retry-After. Failures after which the service may already have processed
// the request, such as a lost connection or a gateway timeout, are not
// retried unless [WithRetryAmbiguous] is set, because repeating them can bill
// the input tokens twice.
//
// # Not covered
//
// Images and Box questions (a beta feature of the service), long structured
// instructions and multipart requests are not supported yet; the Raw fields
// keep everything the service sent.
//
// # Concurrency
//
// A [Client] and every question, state and result type is safe for
// concurrent use; questions, states and results are immutable values.
package jev
