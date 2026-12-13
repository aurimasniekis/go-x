package vad

import (
	"time"

	"github.com/aurimasniekis/go-x/audio"
)

// Defaults applied by [New] to zero fields of a [Config].
const (
	DefaultRate      = 16000
	DefaultLevel     = 0.02
	DefaultSilence   = 700 * time.Millisecond
	DefaultMinSpeech = 200 * time.Millisecond
	DefaultMax       = 30 * time.Second
	DefaultPreroll   = 300 * time.Millisecond
	DefaultTrail     = 200 * time.Millisecond
)

// frameDur is the analysis frame length.
const frameDur = 20 * time.Millisecond

// Noise floor tracking: it follows a quieter level quickly and a louder
// one slowly, and is frozen while speech is in progress.
const (
	floorDown = 0.2
	floorUp   = 0.005
	floorMult = 3.0
)

// Config tunes a [Detector]. Every zero field takes the default shown.
type Config struct {
	// Rate is the sample rate of the audio pushed in; default
	// [DefaultRate] (16 kHz).
	Rate int
	// Level is the minimum RMS level (0 to 1) of voiced audio; default
	// [DefaultLevel]. The effective threshold is raised to three times the
	// tracked noise floor when that is higher.
	Level float64
	// Silence is how long audio must stay unvoiced to end an utterance;
	// default [DefaultSilence].
	Silence time.Duration
	// MinSpeech is how much voiced audio starts an utterance; default
	// [DefaultMinSpeech].
	MinSpeech time.Duration
	// Max cuts an utterance that runs this long; default [DefaultMax].
	Max time.Duration
	// Preroll is the audio kept from before the start of speech; default
	// [DefaultPreroll]. A zero field means the default, so pass a tiny
	// value such as time.Nanosecond for effectively none.
	Preroll time.Duration
	// Trail is the trailing silence kept after the last voiced audio;
	// default [DefaultTrail]. It cannot exceed Silence.
	Trail time.Duration
}

// Kind tells what an [Event] reports.
type Kind int

// Event kinds.
const (
	// Start means speech began. Use it for barge-in; it carries no samples.
	Start Kind = iota + 1
	// End means an utterance finished and carries its audio.
	End
)

// String returns "start", "end" or "unknown".
func (k Kind) String() string {
	switch k {
	case Start:
		return "start"
	case End:
		return "end"
	default:
		return "unknown"
	}
}

// Event is a detector decision.
type Event struct {
	// Kind is [Start] or [End].
	Kind Kind
	// Samples is the whole utterance (preroll, speech and trailing
	// silence) for an End event, nil for Start.
	Samples []int16
	// Truncated is true when an End event was forced by [Config.Max]
	// rather than by silence.
	Truncated bool
}

// Detector is the voice activity detector. It is not safe for concurrent
// use. Create one with [New].
type Detector struct {
	frame, minSpeech, silence, maxFrames, preroll, trail int
	level                                                float64

	carry    []int16
	floor    float64
	speaking bool
	hist     [][]int16 // idle: recent frames; speaking: utterance so far
	run      int       // idle: consecutive voiced frames; speaking: consecutive unvoiced
}

// New returns a Detector for cfg, with defaults applied to zero fields.
func New(cfg Config) *Detector {
	if cfg.Rate <= 0 {
		cfg.Rate = DefaultRate
	}
	if cfg.Level <= 0 {
		cfg.Level = DefaultLevel
	}
	pick := func(v, def time.Duration) time.Duration {
		if v <= 0 {
			return def
		}
		return v
	}
	cfg.Silence = pick(cfg.Silence, DefaultSilence)
	cfg.MinSpeech = pick(cfg.MinSpeech, DefaultMinSpeech)
	cfg.Max = pick(cfg.Max, DefaultMax)
	cfg.Preroll = pick(cfg.Preroll, DefaultPreroll)
	cfg.Trail = min(pick(cfg.Trail, DefaultTrail), cfg.Silence)
	frames := func(d time.Duration) int { return max(int((d+frameDur-1)/frameDur), 1) }
	return &Detector{
		frame:     max(int(int64(cfg.Rate)*int64(frameDur)/int64(time.Second)), 1),
		level:     cfg.Level,
		minSpeech: frames(cfg.MinSpeech),
		silence:   frames(cfg.Silence),
		maxFrames: frames(cfg.Max),
		preroll:   int(cfg.Preroll / frameDur),
		trail:     int(cfg.Trail / frameDur),
	}
}

// Speaking reports whether an utterance is in progress.
func (d *Detector) Speaking() bool { return d.speaking }

// Push feeds samples (at [Config.Rate]) of any length and returns the
// events they completed, in order. Audio is processed in 20 ms frames; a
// partial frame is kept for the next call.
func (d *Detector) Push(samples []int16) []Event {
	d.carry = append(d.carry, samples...)
	var events []Event
	for len(d.carry) >= d.frame {
		f := append([]int16(nil), d.carry[:d.frame]...)
		d.carry = d.carry[d.frame:]
		events = d.step(f, events)
	}
	if len(d.carry) == 0 {
		d.carry = nil
	}
	return events
}

func (d *Detector) voiced(f []int16) bool {
	lv := audio.Level(f)
	return lv > max(d.level, floorMult*d.floor)
}

func (d *Detector) step(f []int16, events []Event) []Event {
	voiced := d.voiced(f)
	if !d.speaking {
		return d.stepIdle(f, voiced, events)
	}
	d.hist = append(d.hist, f)
	if voiced {
		d.run = 0
	} else {
		d.run++
	}
	switch {
	case d.run >= d.silence:
		keep := len(d.hist) - d.run + d.trail
		events = append(events, Event{Kind: End, Samples: flatten(d.hist[:keep])})
		d.reset()
	case len(d.hist) >= d.maxFrames:
		events = append(events, Event{Kind: End, Samples: flatten(d.hist), Truncated: true})
		d.reset()
	}
	return events
}

func (d *Detector) stepIdle(f []int16, voiced bool, events []Event) []Event {
	if voiced {
		d.run++
	} else {
		d.run = 0
		lv := audio.Level(f)
		rate := floorUp
		if lv < d.floor {
			rate = floorDown
		}
		d.floor += (lv - d.floor) * rate
	}
	d.hist = append(d.hist, f)
	if d.run >= d.minSpeech {
		d.speaking = true
		d.run = 0
		return append(events, Event{Kind: Start})
	}
	if keep := d.preroll + d.run; len(d.hist) > keep {
		d.hist = append(d.hist[:0], d.hist[len(d.hist)-keep:]...)
	}
	return events
}

func (d *Detector) reset() {
	d.speaking = false
	d.hist = nil
	d.run = 0
}

// Flush ends the utterance in progress, if any, and returns its audio
// (including any partial frame still pending) without waiting for silence;
// it returns nil when no speech is in progress. Audio that has not yet
// reached [Config.MinSpeech] is discarded. Use it at the end of a stream.
// The noise floor is kept, so the Detector can be reused.
func (d *Detector) Flush() []int16 {
	var out []int16
	if d.speaking {
		out = flatten(d.hist[:len(d.hist)-min(d.run, len(d.hist))+min(d.run, d.trail)])
		// A pending partial frame follows dropped silence only when
		// no silence was dropped, otherwise it would leave a gap.
		if d.run <= d.trail {
			out = append(out, d.carry...)
		}
	}
	d.reset()
	d.carry = nil
	return out
}

func flatten(frames [][]int16) []int16 {
	n := 0
	for _, f := range frames {
		n += len(f)
	}
	out := make([]int16, 0, n)
	for _, f := range frames {
		out = append(out, f...)
	}
	return out
}
