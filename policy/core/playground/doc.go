// Package playground is an HTTP handler for trying policies: a caller sends
// policies, a schema and inputs, and gets back whether they compile, what they
// decide and why, how a test file fares and what differs between two sets.
//
// # Entry points
//
// [New] returns a [Handler]. Mount it with http.StripPrefix behind the
// application's own authentication, and add no permissive CORS policy to it:
// only its JSON content type keeps other sites' pages from posting to it. It serves POST /validate, /evaluate,
// /explain, /test, /compare and /vocabulary with JSON bodies. An answer with
// status 422 lists what is wrong and where in [Response.Problems].
//
// # What it cannot do
//
// The handler compiles with an engine of its own: it takes no [policy.Engine],
// so no function of the application can be reached from a request. It is given
// declarations of obligation and result types and can enable the pure standard
// functions. It keeps nothing between requests, holds no credential, reads no
// header but Content-Type and starts no request, file access or log of its own.
//
// # Bounds
//
// Requests, responses, policies, inputs, cases, running requests and time are
// bounded, by default more tightly than in [policy.Limits]. See the
// playground guide for the numbers and for what is not promised.
//
// # Concurrency and zero values
//
// A Handler is safe for concurrent use. The zero Handler is not usable.
package playground
