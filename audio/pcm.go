package audio

import (
	"encoding/binary"
	"math"
	"time"
)

// PCM is mono signed 16-bit audio at a sample rate in hertz. The zero value
// is valid empty audio. A PCM is plain data and is safe for concurrent reads;
// methods never modify the receiver's Samples.
type PCM struct {
	// Rate is the sample rate in hertz, for example 16000 or 24000.
	Rate int
	// Samples are the mono samples, in time order.
	Samples []int16
}

// FromBytes decodes little-endian signed 16-bit samples at rate hertz. A
// trailing odd byte is ignored.
func FromBytes(rate int, le []byte) PCM {
	n := len(le) / 2
	s := make([]int16, n)
	for i := range s {
		s[i] = int16(binary.LittleEndian.Uint16(le[2*i:]))
	}
	return PCM{Rate: rate, Samples: s}
}

// Bytes encodes the samples as little-endian signed 16-bit bytes, the
// "pcm_s16le" format most speech APIs use.
func (p PCM) Bytes() []byte {
	b := make([]byte, 2*len(p.Samples))
	for i, v := range p.Samples {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(v))
	}
	return b
}

// Duration returns the length of the audio, or 0 when Rate is not positive.
func (p PCM) Duration() time.Duration {
	if p.Rate <= 0 {
		return 0
	}
	return time.Duration(int64(len(p.Samples)) * int64(time.Second) / int64(p.Rate))
}

// Level returns the root-mean-square amplitude of the samples, from 0
// (silence or no samples) to 1 (a full-scale square wave).
func (p PCM) Level() float64 {
	return Level(p.Samples)
}

// Level returns the root-mean-square amplitude of samples, from 0 to 1.
func Level(samples []int16) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, v := range samples {
		f := float64(v)
		sum += f * f
	}
	return math.Sqrt(sum/float64(len(samples))) / 32768
}

// Resample returns the audio converted to rate hertz by linear
// interpolation, which is adequate for speech and cheap enough for real-time
// use. It applies no anti-alias filter, so downsampling folds content above
// the new Nyquist rate into the band (48 kHz to 16 kHz aliases 8-24 kHz). The first sample is preserved and the duration stays the same to
// within one sample. When rate equals p.Rate the receiver is returned as is
// (sharing Samples). When either rate is not positive the result is the
// empty PCM.
func (p PCM) Resample(rate int) PCM {
	if rate <= 0 || p.Rate <= 0 {
		return PCM{}
	}
	if rate == p.Rate || len(p.Samples) == 0 {
		return PCM{Rate: rate, Samples: p.Samples}
	}
	src := p.Samples
	from, to := int64(p.Rate), int64(rate)
	n := max((int64(len(src))*to+from/2)/from, 1)
	out := make([]int16, n)
	last := int64(len(src) - 1)
	for i := range out {
		num := int64(i) * from
		idx := num / to
		if idx >= last {
			out[i] = src[last]
			continue
		}
		frac := float64(num%to) / float64(to)
		a, b := float64(src[idx]), float64(src[idx+1])
		out[i] = int16(math.Round(a + (b-a)*frac))
	}
	return PCM{Rate: rate, Samples: out}
}
