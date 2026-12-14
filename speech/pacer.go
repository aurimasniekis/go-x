package speech

import (
	"errors"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/audio"
)

// Defaults of [NewPacer].
const (
	// DefaultPacerRate is the sink sample rate of a Pacer created with a
	// non-positive rate: 48 kHz.
	DefaultPacerRate = 48000
	// DefaultPacerFrame is the frame duration of a Pacer created with a
	// non-positive duration: 10 ms.
	DefaultPacerFrame = 10 * time.Millisecond
	// DefaultPrebuffer is how much audio a streaming take must have before
	// it starts playing, so it does not run dry right away.
	DefaultPrebuffer = 200 * time.Millisecond
)

// Played reports a take that a [Pacer] has finished with.
type Played struct {
	// ID is the id the take was pushed with.
	ID string
	// Err is how the take ended: nil when it played to the end, otherwise
	// the failure it ended with ([Take.Done]) or [ErrStopped].
	Err error
}

// PacerOption configures [NewPacer].
type PacerOption func(*pacerConfig)

type pacerConfig struct {
	prebuffer time.Duration
}

// WithPrebuffer sets how much audio a take that is still arriving must hold
// before it starts playing; a take that has ended starts at once.
// Default [DefaultPrebuffer]. A negative d counts as zero.
func WithPrebuffer(d time.Duration) PacerOption {
	return func(c *pacerConfig) { c.prebuffer = max(d, 0) }
}

// Pacer plays queued [Take]s through a sink that wants fixed-size frames at
// fixed times, such as an audio device or an RTP sender. The sink's ticker
// calls [Pacer.Next] once per frame; Next returns exactly one frame at the
// sink's rate: the next audio of the head take (converted on the fly) or
// silence when nothing is playing. Takes play in the order they were pushed,
// the next one starting after the previous one has ended.
//
// A take that runs dry while it is playing, because synthesis is slower
// than real time, yields silence and is counted in [Pacer.Gaps]. The Pacer
// has no goroutine and no clock of its own, which makes it deterministic.
// All methods are safe for concurrent use, so a barge-in handler may call
// [Pacer.Stop] while the ticker calls Next. The zero value is not usable;
// create one with [NewPacer].
type Pacer struct {
	rate   int
	frame  int // samples per frame
	prebuf time.Duration

	mu    sync.Mutex
	queue []*pacerItem
	gaps  int
}

type pacerItem struct {
	id      string
	take    *Take
	pos     int
	started bool
	chunker *audio.Chunker
	ready   [][]int16
	flushed bool
}

// NewPacer returns a Pacer that produces frames of the given duration at rate
// hertz. A non-positive rate selects [DefaultPacerRate] and a non-positive
// frame selects [DefaultPacerFrame].
func NewPacer(rate int, frame time.Duration, opts ...PacerOption) *Pacer {
	if rate <= 0 {
		rate = DefaultPacerRate
	}
	if frame <= 0 {
		frame = DefaultPacerFrame
	}
	cfg := pacerConfig{prebuffer: DefaultPrebuffer}
	for _, o := range opts {
		o(&cfg)
	}
	n := max(int(int64(rate)*int64(frame)/int64(time.Second)), 1)
	return &Pacer{rate: rate, frame: n, prebuf: cfg.prebuffer}
}

// FrameSamples returns the number of samples in every frame [Pacer.Next]
// returns.
func (p *Pacer) FrameSamples() int { return p.frame }

// frameDuration returns the frame length rounded up to a whole nanosecond,
// so that converting it back to samples yields exactly p.frame.
func (p *Pacer) frameDuration() time.Duration {
	n, r := int64(p.frame)*int64(time.Second), int64(p.rate)
	return time.Duration((n + r - 1) / r)
}

// Push queues t to play after everything already queued, under id.
func (p *Pacer) Push(id string, t *Take) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = append(p.queue, &pacerItem{
		id:      id,
		take:    t,
		chunker: audio.NewChunker(p.rate, p.frameDuration()),
	})
}

// Stop cuts everything off at once, for barge-in: it stops every queued
// take ([Take.Stop]), empties the queue and returns the ids of the takes
// that had not finished, oldest first. The next frame is silence.
func (p *Pacer) Stop() []string {
	p.mu.Lock()
	queue := p.queue
	p.queue = nil
	p.mu.Unlock()
	ids := make([]string, 0, len(queue))
	for _, it := range queue {
		ids = append(ids, it.id)
		it.take.Stop()
	}
	return ids
}

// Pending returns the number of takes queued, including the one playing.
func (p *Pacer) Pending() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queue)
}

// Gaps returns how many frames were silence because the playing take had not
// delivered enough audio yet.
func (p *Pacer) Gaps() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.gaps
}

// Next returns the next frame, always [Pacer.FrameSamples] long and owned by
// the caller, and the takes that finished since the previous call, oldest
// first. A take is reported after its last frame has been returned (or
// immediately when it ended without audio).
func (p *Pacer) Next() (frame []int16, ended []Played) {
	p.mu.Lock()
	defer p.mu.Unlock()
	frame = make([]int16, p.frame)
	for len(p.queue) > 0 {
		it := p.queue[0]
		if !it.started {
			st := it.take.Snapshot()
			need := int(int64(p.prebuf) * int64(it.take.Rate()) / int64(time.Second))
			if !st.Done && st.Samples < need {
				return frame, ended // wait for the prebuffer: silence, not a gap
			}
			it.started = true
		}
		switch f, st := p.step(it); st {
		case stepFrame:
			copy(frame, f)
			return frame, ended
		case stepDry:
			p.gaps++
			return frame, ended
		default: // stepEnded
			ended = append(ended, Played{ID: it.id, Err: it.take.Snapshot().Err})
			p.queue[0] = nil
			p.queue = p.queue[1:]
		}
	}
	return frame, ended
}

type stepResult int

const (
	stepFrame stepResult = iota
	stepDry
	stepEnded
)

// step produces the next frame of it, reading the take as needed.
func (p *Pacer) step(it *pacerItem) ([]int16, stepResult) {
	if st := it.take.Snapshot(); st.Done && errors.Is(st.Err, ErrStopped) {
		it.ready = nil // a stopped take is cut at once, buffered audio included
		return nil, stepEnded
	}
	rate := it.take.Rate()
	buf := make([]int16, p.frame*rate/p.rate+2)
	for len(it.ready) == 0 {
		if it.flushed {
			return nil, stepEnded
		}
		n := it.take.Read(it.pos, buf)
		if n > 0 {
			it.pos += n
			it.ready = it.chunker.Push(audio.PCM{Rate: rate, Samples: buf[:n]})
			continue
		}
		st := it.take.Snapshot()
		if !st.Done || it.pos < st.Samples {
			return nil, stepDry
		}
		it.flushed = true
		if rest := it.chunker.Rest(); len(rest) > 0 {
			padded := make([]int16, p.frame)
			copy(padded, rest)
			it.ready = [][]int16{padded}
		}
	}
	f := it.ready[0]
	it.ready = it.ready[1:]
	return f, stepFrame
}
