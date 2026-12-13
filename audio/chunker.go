package audio

import "time"

// Defaults used by [NewChunker] for non-positive arguments.
const (
	// DefaultChunkRate is the sample rate of a Chunker created with a
	// non-positive rate: 16 kHz, what speech recognition APIs usually take.
	DefaultChunkRate = 16000
	// DefaultChunkFrame is the frame duration of a Chunker created with a
	// non-positive duration: 100 ms, a common streaming chunk size.
	DefaultChunkFrame = 100 * time.Millisecond
)

// Chunker converts pushed audio of any sample rate to a target rate and
// cuts it into frames of a fixed duration. It is the usual first stage of
// streaming audio to a recognition API.
//
// Each push is resampled on its own, so with a rate conversion the
// interpolation restarts at push boundaries; for speech this is inaudible.
// A Chunker is not safe for concurrent use. The zero value is not usable;
// create one with [NewChunker].
type Chunker struct {
	rate  int
	frame int
	buf   []int16
}

// NewChunker returns a Chunker that emits frames of the given duration at
// rate hertz. A non-positive rate selects [DefaultChunkRate] and a
// non-positive frame selects [DefaultChunkFrame]. The frame is at least one
// sample.
func NewChunker(rate int, frame time.Duration) *Chunker {
	if rate <= 0 {
		rate = DefaultChunkRate
	}
	if frame <= 0 {
		frame = DefaultChunkFrame
	}
	n := max(int(int64(rate)*int64(frame)/int64(time.Second)), 1)
	return &Chunker{rate: rate, frame: n}
}

// Rate returns the target sample rate of the frames.
func (c *Chunker) Rate() int { return c.rate }

// FrameSamples returns the number of samples in every frame.
func (c *Chunker) FrameSamples() int { return c.frame }

// Push resamples p to the target rate, adds it to the pending audio and
// returns every complete frame, oldest first. Each frame is a separate
// slice that the caller owns. Audio with a non-positive Rate is dropped.
func (c *Chunker) Push(p PCM) [][]int16 {
	if p.Rate <= 0 {
		return nil
	}
	c.buf = append(c.buf, p.Resample(c.rate).Samples...)
	var frames [][]int16
	for len(c.buf) >= c.frame {
		frames = append(frames, append([]int16(nil), c.buf[:c.frame]...))
		c.buf = c.buf[c.frame:]
	}
	if len(c.buf) == 0 {
		c.buf = nil
	}
	return frames
}

// Rest returns the pending audio that does not fill a frame (possibly
// none) and empties the Chunker, so it can be reused for the next stream.
func (c *Chunker) Rest() []int16 {
	r := c.buf
	c.buf = nil
	return r
}
