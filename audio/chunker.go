package audio

import (
	"math"
	"time"
)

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
// Rate conversion is stateful across pushes (linear interpolation, with the
// fractional source position carried over), so the total output length
// depends only on the total input, not on how it was split into pushes. If
// the source rate changes between pushes, the conversion restarts. A Chunker is not safe for concurrent use. The zero value is not usable;
// create one with [NewChunker].
type Chunker struct {
	rate  int
	frame int
	buf   []int16

	// Resampler state for the current source rate.
	srcRate int
	next    int64 // index of the next output sample
	base    int64 // global index of the first sample of the next push
	prev    int16 // last sample seen before base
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
	c.buf = append(c.buf, c.convert(p)...)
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

// convert resamples p to the target rate, continuing from earlier pushes.
func (c *Chunker) convert(p PCM) []int16 {
	if p.Rate == c.rate {
		c.srcRate = 0
		return p.Samples
	}
	if p.Rate != c.srcRate {
		c.srcRate, c.next, c.base = p.Rate, 0, 0
	}
	if len(p.Samples) == 0 {
		return nil
	}
	from, to := int64(p.Rate), int64(c.rate)
	end := c.base + int64(len(p.Samples)) // exclusive global end
	at := func(g int64) float64 {
		if g < c.base {
			return float64(c.prev)
		}
		return float64(p.Samples[g-c.base])
	}
	var out []int16
	for {
		num := c.next * from
		idx := num / to
		if idx+1 >= end {
			break
		}
		frac := float64(num%to) / float64(to)
		a, b := at(idx), at(idx+1)
		out = append(out, int16(math.Round(a+(b-a)*frac)))
		c.next++
	}
	c.prev = p.Samples[len(p.Samples)-1]
	c.base = end
	return out
}
