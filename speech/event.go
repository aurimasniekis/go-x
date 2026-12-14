package speech

import "time"

// EventKind says what an [Event] reports.
type EventKind int

// Event kinds.
const (
	// SpeechStarted means the provider heard speech begin. It carries no
	// text; use it for barge-in.
	SpeechStarted EventKind = iota + 1
	// Partial is an unstable transcript of the utterance in progress. Each
	// partial replaces the previous one.
	Partial
	// Final is a finished utterance and ends a turn. Its text is stable.
	Final
)

// String returns "speech_started", "partial", "final" or "unknown".
func (k EventKind) String() string {
	switch k {
	case SpeechStarted:
		return "speech_started"
	case Partial:
		return "partial"
	case Final:
		return "final"
	}
	return "unknown"
}

// Event is something a [RecognitionStream] heard.
type Event struct {
	// Kind is the event kind.
	Kind EventKind
	// Text is the transcript so far (Partial) or the whole utterance
	// (Final); empty for SpeechStarted.
	Text string
	// Words holds per-word details when the provider reports them; nil
	// otherwise.
	Words []Word
	// Language is the detected or configured language code, if known.
	Language string
}

// Word is one recognized word with its timing.
type Word struct {
	// Text is the word.
	Text string
	// Start and End are offsets from the start of the stream's audio.
	Start, End time.Duration
	// Speaker identifies the speaker when the provider separates speakers.
	Speaker string
}

// Transcript is the result of transcribing a whole recording.
type Transcript struct {
	// Text is the full transcript.
	Text string
	// Words holds per-word details when the provider reports them.
	Words []Word
	// Language is the detected or configured language code, if known.
	Language string
}
