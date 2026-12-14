---
title: Errors, secrets and testing
weight: 20
summary: "How Deepgram failures map onto the speech error vocabulary, how the API key is kept out of output, and how to test against a fake server."
---

## Error mapping

Failures are `*speech.ProviderError` values with `Provider` `"deepgram"`, the
vendor's code and message, and the HTTP status for failed requests and
handshakes.

| Situation | Sentinel |
| --------- | -------- |
| 401 and 403, `INVALID_AUTH`, `INSUFFICIENT_PERMISSIONS` | `speech.ErrUnauthorized` |
| 402, `INSUFFICIENT_CREDITS` | `speech.ErrQuotaExceeded` |
| 429, `TOO_MANY_REQUESTS`, close code 1013 | `speech.ErrRateLimited` |
| other 4xx, `BAD_REQUEST`, close code 1008 (`DATA-0000`, undecodable audio) | `speech.ErrInvalidRequest` |
| 5xx, close code 1011, dropped connection, flush timeout | `speech.ErrUnavailable` |
| close without `CloseSend`, idle timeout (`NET-0001`) | `speech.ErrSessionEnded` |

`speech.IsFatal` and `speech.IsTemporary` therefore classify them correctly,
and `speech.Resilient` retries temporary errors and falls back on fatal ones.

## The API key

The key travels only in the `Authorization: Token ...` header. Errors, `slog`
output and `fmt` printing of a `Client` never contain it, even when the
server echoes it in an error message; the debug log of `WithLogger` never
receives it. The client never follows redirects.

## Testing

Point `WithBaseURL` at an `httptest` server. For `Recognize` accept the
upgrade (for example with `github.com/coder/websocket`), read the binary audio
frames and the `Finalize` and `CloseStream` text messages, and answer with
the JSON messages of the API: `{"type":"Results","is_final":true,"speech_final":true,"channel":{"alternatives":[{"transcript":"..."}]}}`,
then `{"type":"Metadata"}` and a normal close for `CloseStream`. `Transcribe`
needs a plain handler that answers with `{"results":{"channels":[...]}}`. Timers
(KeepAlive and the flush timeout) run on the clock of `WithClock`, so tests use
`clock.NewFake` instead of sleeping. The module's own tests are a working
reference, and the conformance suite `speechtest.Run` runs against such a
server.

A live check is available and skipped by default: set `DEEPGRAM_API_KEY` and
run `go test -run TestLive -v` in the module (it sends a second of silence).
