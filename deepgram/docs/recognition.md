---
title: Recognition
weight: 10
summary: "Live Deepgram sessions: audio, partial and final events, utterance ends, KeepAlive, the end of a stream and batch transcription."
---

`Recognize` opens a live session on `/v1/listen` and returns once it is
connected, so a bad key is returned from `Recognize` itself, where
`speech.Resilient` can switch to a fallback.

## Audio

`Write` accepts any sample rate; the audio is converted to mono 16 kHz
(`WithSampleRate`; use 8000 for telephone audio) and sent as linear16 binary
frames of 100 ms. `WithUsage` receives the seconds of audio written.

The query string asks for `interim_results`, `vad_events`, `endpointing`
(`WithEndpointing`, 300 ms by default; zero turns it off),
`utterance_end_ms` (`WithUtteranceEnd`, one second by default; zero turns
it off) and `smart_format` (`WithSmartFormat`). `WithModel`,
`WithLanguage` (`"multi"` for Nova-3 multilingual) and `WithDiarize` are
sent as `model`, `language` and `diarize`.

## Events

| Deepgram message | Event |
| ---------------- | ----- |
| `SpeechStarted` | `speech.SpeechStarted` |
| `Results`, `is_final: false` | `speech.Partial` with the utterance so far |
| `Results`, `is_final: true` | held back; a `Partial` shows the stable text |
| `Results`, `speech_final: true` or `from_finalize: true` | `speech.Final` with the whole utterance |
| `UtteranceEnd` | `speech.Final` for a pending utterance, otherwise nothing |
| `Metadata` after `CloseSend` | the end of the stream |

Deepgram finalizes an utterance in segments (`is_final`) and marks its end
with `speech_final` (the silence set by endpointing) or, later, with
`UtteranceEnd` (a gap between words, which also covers noisy audio). The
stream joins the segments of an utterance into one `Final`, with the words
of all of them (`Words`, punctuated when smart formatting is on, with
`Speaker` when diarization is on). Interim text is the finalized segments
plus the current interim one, so every `Partial` is the transcript of the
whole utterance so far. Transcripts without text are dropped.

## KeepAlive

Deepgram closes a socket that receives neither audio nor a message for ten
seconds. The stream sends `{"type":"KeepAlive"}` whenever nothing has been
sent for `WithKeepAlive` (five seconds by default; zero turns it off), so a
pause in the audio is safe. Pausing the audio source does not need any
action.

## Ending

`CloseSend` sends the rest of the audio, a `Finalize` message (flush
everything still being processed) and a `CloseStream` message. The server
answers with the remaining results, a `Metadata` message and a normal close;
`Events` delivers an utterance that was still open as a final and ends at
that point. If the server stays silent for `WithFlushTimeout` (ten seconds
by default; every server message restarts it), the segments it had already
finalized are delivered as a final and `Events` then yields a
`*speech.ProviderError` wrapping `speech.ErrUnavailable`: the end of the
transcript may be missing. A whole recording written faster than real time
(a voice note) belongs in `Transcribe`, not in a stream.

Canceling the context of one `Write` or `CloseSend` fails that call with
the context's error and leaves the session alive; the call may block until
the socket accepts the data, and `Close` unblocks it. Text in languages
written without spaces (Japanese, Chinese) gets a space between the
segments of one utterance.
`CloseSend` with no audio written ends the stream at once.

When the server ends a session by itself (a normal close without
`CloseSend`, or the ten second idle timeout), the utterance in progress is
delivered first and `Events` then yields a `*speech.ProviderError` wrapping
`speech.ErrSessionEnded`. That is not a provider failure: `speech.Resilient`
reconnects on the next audio and never shows it.

Canceling the context given to `Recognize` ends the stream, and `Events` and
`Write` return the context's error. `Close` ends the stream quietly.

## Batch

`Transcribe` uploads the recording as a WAV file to `POST /v1/listen` and
returns the text, the word timing and the language: the one Deepgram detects
(`WithDetectLanguage`), the one it names for the alternative (multilingual
models) or the one set with `WithLanguage`. Audio without speech gives an
empty transcript. Use it with `speech.NewSegmented` and a voice activity
detector for streaming recognition without the WebSocket.
