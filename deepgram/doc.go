// Package deepgram implements the [speech] interfaces against the Deepgram
// API: live speech recognition over the /v1/listen WebSocket (Nova models) and
// batch transcription over POST /v1/listen. It speaks HTTP and WebSocket in
// pure Go (no cgo).
//
// # Entry points
//
// [New] returns a [Client] that implements [speech.Recognizer] and
// [speech.Transcriber]:
//
//   - [Client.Recognize]: a live session with interim and final transcripts,
//     speech-start events for barge-in, KeepAlive messages while the audio is
//     idle and a clean end (Finalize, CloseStream and the server's
//     closing Metadata, with a silence timeout as the safety net). Put it behind [speech.NewResilient] for retries and
//     a fallback provider.
//   - [Client.Transcribe]: a whole recording as one request, with word timing.
//     [speech.NewSegmented] with a voice activity detector turns it into a
//     streaming recognizer.
//
// # Errors
//
// Every service failure is a [*speech.ProviderError] named "deepgram":
// invalid keys and missing permissions are [speech.ErrUnauthorized],
// exhausted credit is [speech.ErrQuotaExceeded], throttling and concurrency
// limits are [speech.ErrRateLimited], bad requests and undecodable audio are
// [speech.ErrInvalidRequest], and dropped connections and 5xx are
// [speech.ErrUnavailable]. A session closed by the server, including its idle
// timeout, ends a live stream with [speech.ErrSessionEnded], which is not a
// failure.
//
// # Usage
//
// [WithUsage] receives the seconds of audio sent, from every Write and
// Transcribe call.
//
// # Secrets, zero values and concurrency
//
// The API key is sent in the Authorization header only. It never appears in
// URLs, errors, logs or in the output of fmt and slog for a [Client]. The
// client never follows redirects. The zero Client is not usable; its methods
// return errors wrapping [speech.ErrInvalidOption]. A Client is immutable and
// safe for concurrent use; streams follow the contracts of package speech.
// Nothing is logged without [WithLogger], and tests can point [WithBaseURL]
// at a local fake server.
package deepgram
