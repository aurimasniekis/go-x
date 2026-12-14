---
title: Recognition
weight: 20
summary: "Scribe realtime with commit strategies, partial and final events, word timing, normal session ends, and batch transcription."
---

`Recognize` opens a Scribe realtime session and returns once it is connected,
so a bad key is returned from `Recognize` itself, where `speech.Resilient`
can switch to a fallback.

## Audio

`Write` accepts any sample rate; the audio is converted to 16 kHz and sent in
100 ms chunks. Scribe starts transcribing after about 2 seconds of audio.
`WithUsage` receives the seconds of audio written.

## Commit strategies

| Strategy | Meaning |
| -------- | ------- |
| `CommitTurnPrediction` | default for `scribe_v3_live`: the model predicts the end of a turn; every commit is a turn |
| `CommitVAD` | the server commits on voice activity (default for other realtime models) |
| `CommitManual` | transcripts are committed only when you call `CloseSend` |

Every `partial_transcript` becomes a `speech.Partial` event and every
`committed_transcript` a `speech.Final`. Transcripts without speech, such as
`(silence)`, are dropped. With `WithWords(true)`, finals come from the
timestamped message and carry `Words`.

## Ending

`CloseSend` sends the rest of the audio with a commit (an empty tail is
padded with 10 ms of silence to carry it) and waits for the transcript of
the last audio. With `CommitManual` that is the first commit. With turn
prediction or VAD the server may still have commits of earlier audio in
flight (a voice note is written faster than real time), so `Events` ends once
the server has been quiet for `WithFlushQuiet` (default two seconds) after a
commit; every transcript restarts the wait, and a partial transcript that is
still waiting for its commit holds `Events` open. If the end has not come
within `WithFlushTimeout`, `Events` ends with a `*speech.ProviderError`
wrapping `speech.ErrUnavailable`: the end of the transcript may be missing.

The protocol has no end marker, so with turn prediction or VAD the end after
`CloseSend` is best effort. `CommitManual` (the only commit is yours) and
`Transcribe` are the deterministic paths. Use `Transcribe` for voice notes.

When the server ends the session by itself, because of its session time limit
or too little audio activity, `Events` yields a `*speech.ProviderError`
wrapping `speech.ErrSessionEnded`. That is not a provider failure:
`speech.Resilient` reconnects on the next audio and never shows it.

## Batch

`Transcribe` uploads the recording as a 16 kHz WAV to the Speech to Text API
(`scribe_v2` by default, `WithTranscribeModel`) and returns the text, the
detected language and word timing. Spacing and audio-event entries are
skipped.
