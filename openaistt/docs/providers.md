---
title: Providers, errors and testing
weight: 10
summary: "Base URLs and options for OpenAI, Groq and whisper.cpp, how failures map onto the speech error vocabulary, how the API key is kept out of output, and how to test against a fake server."
---

## Providers

The base URL includes the API version prefix; the request goes to the base URL plus `/audio/transcriptions`.

| Provider | Base URL | Model | Notes |
| -------- | -------- | ----- | ----- |
| OpenAI | default | `gpt-4o-transcribe` (default), `whisper-1` | `WithWords` needs `whisper-1` |
| Groq | `https://api.groq.com/openai/v1` | `whisper-large-v3-turbo` | `WithName("groq")` |
| whisper.cpp server | `http://localhost:8080` | ignored | `WithPath("/inference")`, no key (`New("", ...)`), `WithModel("")` |

A key may be empty only with a custom base URL; no `Authorization` header is sent then. `WithName` sets the provider name in errors, usage and `Name`, so a fallback chain of two clients stays readable.

## Streaming

`Transcribe` takes a whole recording. For live audio wrap the client with `speech.Segmented` and `vad.Config`: the detector cuts utterances, each is uploaded as a 16 kHz WAV and returned as one final event; there are no partials. A transcription error ends the stream, so wrap it in `speech.NewResilient` to retry or fall back. `WithUsage` receives the seconds of audio uploaded by each call.

## Error mapping

Failures are `*speech.ProviderError` values with the provider name, the vendor's code and message and the HTTP status. A canceled context returns the context's error.

| Situation | Sentinel |
| --------- | -------- |
| 401, 403, `invalid_api_key` | `speech.ErrUnauthorized` |
| 402, `insufficient_quota` (reported as a 429) | `speech.ErrQuotaExceeded` |
| 429, `rate_limit_exceeded` | `speech.ErrRateLimited` |
| other 4xx (unsupported file, unknown model, 413) | `speech.ErrInvalidRequest` |
| 408, 5xx, failed connection, unexpected redirect | `speech.ErrUnavailable` |

`speech.IsFatal` and `speech.IsTemporary` therefore classify them correctly.

## The API key

The key travels only in the `Authorization` header. Errors, `slog` output and `fmt` printing of a `Client` never contain it, even when the server echoes it in an error message.

## Testing

Point `WithBaseURL` at an `httptest` server that answers `{"text":"..."}` and read the multipart upload with `r.MultipartReader()`; the `file` part is a WAV that `audio.DecodeWAV` reads. Run `speechtest.Run` against `speech.Segmented(client, vad.Config{})` to check the stream contract.
