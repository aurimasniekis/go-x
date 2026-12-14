// Package jevtest is a fake Jev server for tests of code that uses
// [github.com/aurimasniekis/go-x/llm/jev]. It makes no network calls beyond
// a loopback listener and needs no API key.
//
// # Overview
//
// [NewServer] starts an httptest server that speaks the System One wire
// protocol: POST /v1/systemone and GET /v1/models, with bearer
// authentication. Point a client at [Server.URL] with jev.WithBaseURL.
//
// Without a script the server answers every question itself, uniformly:
// a Noul at 0.5, a Choice with every option equally likely (the first
// option in name order is chosen), a Score with every level equally likely.
// That is enough to exercise plumbing. To test decisions, script the
// replies: [Server.Enqueue] queues one [Reply] per call (use [OK] and the
// answer helpers [Noul], [Choice] and [Score], or [Fail] for errors), and
// [Server.Handle] computes replies from the [Call].
//
// [Server.Calls] returns what the server received, so tests can assert on
// the model, the state and the questions that were sent. [Run] is a
// conformance suite for client setups.
//
// # Concurrency
//
// A Server is safe for concurrent use; replies are consumed in the order
// calls arrive.
package jevtest
