---
title: Errors, secrets and testing
weight: 30
summary: "How ElevenLabs failures map onto the speech error vocabulary, how the API key is kept out of output, and how to test against a fake server."
---

## Error mapping

Failures are `*speech.ProviderError` values with `Provider` `"elevenlabs"`, the
vendor's code and message, and the HTTP status for failed requests and
handshakes.

| Situation | Sentinel |
| --------- | -------- |
| 401 and 403, invalid key, `auth_error` | `speech.ErrUnauthorized` |
| quota or credits used up (also reported as a 401), 402 | `speech.ErrQuotaExceeded` |
| 429, too many concurrent requests, `rate_limited`, close code 1013 | `speech.ErrRateLimited` |
| other 4xx, `input_error`, `chunk_size_exceeded` | `speech.ErrInvalidRequest` |
| 5xx, dropped connection, close before the text ended | `speech.ErrUnavailable` |
| `session_time_limit_exceeded`, `insufficient_audio_activity` | `speech.ErrSessionEnded` |

`speech.IsFatal` and `speech.IsTemporary` therefore classify them correctly,
and `speech.Resilient` retries temporary errors and falls back on fatal ones.

## The API key

The key travels only in the `xi-api-key` header. Errors, `slog` output and
`fmt` printing of a `Client` never contain it, even when the server echoes it
in an error message; the debug log of `WithLogger` never receives it.

## Testing

Point `WithBaseURL` at an `httptest` server. For the WebSocket endpoints accept
the upgrade (for example with `github.com/coder/websocket`) and answer with the
JSON messages of the API: `{"audio": "<base64 pcm>", "alignment": {...}}` for
synthesis and `{"message_type": "partial_transcript", "text": "..."}` for Scribe.
The module's own tests are a working reference, and the conformance suites
`speechtest.Run` and `speechtest.RunSynthesizer` run against such a server.

A live check is available and skipped by default: set `ELEVENLABS_API_KEY` and
run `go test -run TestLive -v` in the module (it spends a few characters of
quota).
