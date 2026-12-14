// Package elevenlabs implements the [speech] interfaces against the
// ElevenLabs API: streaming and whole-line text to speech, streaming (Scribe
// realtime) and batch speech recognition, and a voice listing. It speaks
// HTTP and WebSocket in pure Go (no cgo).
//
// # Entry points
//
// [New] returns a [Client] that implements [speech.StreamSynthesizer],
// [speech.Synthesizer], [speech.Recognizer] and [speech.Transcriber]:
//
//   - [Client.SynthesizeStream]: text arrives piece by piece, audio chunks
//     with per-character alignment come out on one clock. Models eleven_v3*
//     and eleven_v4* (default [DefaultModel], eleven_v4_turbo) use the Text
//     to Dialog WebSocket and speak audio tags such as [laughs]; other
//     models (eleven_flash_v2_5, eleven_multilingual_v2) use the Text to
//     Speech WebSocket, where tags are stripped. Feed a [speech.Take] with
//     [speech.Fill].
//   - [Client.Synthesize]: a whole line over the with-timestamps endpoints.
//   - [Client.Recognize]: Scribe realtime (scribe_v3_live) with partial and
//     final transcripts, behind [speech.NewResilient] if you want retries and
//     a fallback provider.
//   - [Client.Transcribe]: batch Scribe (scribe_v2) over multipart upload.
//   - [Client.Voices]: the account's voices, for a settings page.
//
// # Errors
//
// Every service failure is a [*speech.ProviderError] named "elevenlabs":
// invalid keys are [speech.ErrUnauthorized], exhausted credit is
// [speech.ErrQuotaExceeded] (ElevenLabs reports it as a 401 with a quota
// status; that is recognized), throttling and concurrency limits are
// [speech.ErrRateLimited], bad requests are [speech.ErrInvalidRequest], and
// dropped connections and 5xx are [speech.ErrUnavailable]. Scribe's session
// time limit and low audio activity end a recognition stream with
// [speech.ErrSessionEnded], which is not a failure.
//
// # Secrets, zero values and concurrency
//
// The API key is sent in the xi-api-key header only. It never appears in
// URLs, errors, logs or in the output of fmt and slog for a [Client].
// The zero Client is not usable; its methods return errors wrapping
// [speech.ErrInvalidOption]. A Client is immutable and safe for concurrent
// use; streams follow the contracts of package speech. Nothing is logged
// without [WithLogger], and tests can point [WithBaseURL] at a local fake.
package elevenlabs
