// Package openaistt implements [speech.Transcriber] against any
// OpenAI-compatible speech to text API: POST /audio/transcriptions with a
// multipart WAV upload. It works with OpenAI (gpt-4o-transcribe, whisper-1),
// Groq, a local whisper.cpp server and anything else that speaks the same
// protocol, in pure Go (no cgo).
//
// # Entry points
//
// [New] returns a [Client]. [Client.Transcribe] converts a whole recording.
// For live audio wrap the client with [speech.Segmented] and a voice
// activity detector from package audio/vad: every utterance is uploaded on
// its own and arrives as a final event, and [speech.NewResilient] adds
// retries and a fallback provider on top:
//
//	c, _ := openaistt.New(key, openaistt.WithModel("whisper-1"))
//	rec := speech.Segmented(c, vad.Config{})
//
// # Compatible servers
//
// The base URL ([WithBaseURL]) includes the API version prefix, for example
// https://api.groq.com/openai/v1 or http://localhost:8080/v1; the request
// goes to the base URL plus [DefaultPath], which [WithPath] changes for
// servers that serve it elsewhere (whisper.cpp serves /inference). A key is
// optional for a non-default base URL: without one no Authorization header is
// sent. [WithName] sets the provider name that errors, usage and
// [Client.Name] report, so two clients can be told apart in a fallback chain.
//
// # Errors
//
// Every service failure is a [*speech.ProviderError]: bad keys are
// [speech.ErrUnauthorized], exhausted credit (OpenAI reports it as a 429
// insufficient_quota) is [speech.ErrQuotaExceeded], throttling is
// [speech.ErrRateLimited], bad requests are [speech.ErrInvalidRequest], and
// failed connections and 5xx are [speech.ErrUnavailable]. A canceled context
// yields the context's error.
//
// # Secrets, zero values and concurrency
//
// The API key is sent in the Authorization header only. It never appears in
// errors, logs or the output of fmt and slog for a [Client]. The zero Client
// is not usable: its methods return errors wrapping [speech.ErrInvalidOption].
// A Client is immutable and safe for concurrent use. Nothing is logged
// without [WithLogger], and tests can point [WithBaseURL] at a local fake.
package openaistt
