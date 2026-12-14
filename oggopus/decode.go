package oggopus

import (
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/audio"
)

type decodeConfig struct {
	rate   int
	maxDur time.Duration
	err    error
}

// DecodeOption configures [Decode].
type DecodeOption func(*decodeConfig)

// WithRate makes Decode return audio at hz instead of 48 kHz. The Opus decoder
// resamples natively, with a band-limited filter, which sounds better than
// [audio.PCM.Resample]. hz must be 8000, 12000, 16000, 24000 or 48000, else
// Decode returns [ErrInvalidOption]. The default is 48000.
func WithRate(hz int) DecodeOption {
	return func(c *decodeConfig) {
		if !isNativeRate(hz) {
			c.err = errors.Join(c.err, fmt.Errorf("%w: decode rate %d is not 8000, 12000, 16000, 24000 or 48000", ErrInvalidOption, hz))
			return
		}
		c.rate = hz
	}
}

// WithMaxDuration sets the longest audio Decode will produce; longer input
// fails with [ErrTooLong]. It guards against files that expand to far more
// audio than their size suggests. The default is one hour. A non-positive
// value is [ErrInvalidOption].
func WithMaxDuration(d time.Duration) DecodeOption {
	return func(c *decodeConfig) {
		if d <= 0 {
			c.err = errors.Join(c.err, fmt.Errorf("%w: max duration %v", ErrInvalidOption, d))
			return
		}
		c.maxDur = d
	}
}

// Decode decodes a whole Ogg Opus file to mono PCM, 48 kHz unless
// [WithRate] says otherwise. It handles SILK, CELT and hybrid packets of
// every frame size, applies the pre-skip, trims the end using the last
// granule position and applies the header's output gain. Stereo is averaged
// to mono. Only the first Opus stream is decoded; chained streams after its
// end-of-stream page and other streams are ignored. Every page must be
// complete and pass its CRC check.
//
// Decode returns [ErrInvalidOgg] for malformed input (including a panic in
// the codec, which is recovered), [ErrNotOpus] for Ogg without Opus,
// [ErrUnsupported] for multichannel streams and [ErrTooLong] past the
// duration limit. It is safe for concurrent use.
func Decode(ogg []byte, opts ...DecodeOption) (pcm audio.PCM, err error) {
	defer guard(&err)
	cfg := decodeConfig{rate: 48000, maxDur: time.Hour}
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.err != nil {
		return audio.PCM{}, cfg.err
	}
	s, err := parseStream(ogg)
	if err != nil {
		return audio.PCM{}, err
	}
	dec, err := newDecoder(cfg.rate, s.head.channels, s.head.gainQ8)
	if err != nil {
		return audio.PCM{}, err
	}
	ch := s.head.channels
	limit := int(int64(cfg.maxDur) * int64(cfg.rate) / int64(time.Second))
	frame := make([]int16, maxFrameSamples*ch)
	var out []int16
	for i, p := range s.packets {
		if len(p) == 0 {
			continue
		}
		n, err := dec.DecodeInt16(p, frame)
		if err != nil {
			return audio.PCM{}, fmt.Errorf("%w: packet %d: %w", ErrInvalidOgg, i, err)
		}
		if len(out)+n > limit {
			return audio.PCM{}, fmt.Errorf("%w: more than %v", ErrTooLong, cfg.maxDur)
		}
		if ch == 1 {
			out = append(out, frame[:n]...)
			continue
		}
		for j := range n {
			out = append(out, int16((int32(frame[2*j])+int32(frame[2*j+1]))/2))
		}
	}
	skip := min(s.head.preSkip*cfg.rate/48000, len(out))
	out = out[skip:]
	if s.last >= 0 {
		want := max(s.last-int64(s.head.preSkip), 0) * int64(cfg.rate) / 48000
		if want < int64(len(out)) {
			out = out[:want]
		}
	}
	return audio.PCM{Rate: cfg.rate, Samples: out}, nil
}

// Info describes an Ogg Opus file; see [Probe].
type Info struct {
	// Channels is the channel count in the header (1 or 2).
	Channels int
	// InputRate is the sample rate of the original recording, as the encoder
	// recorded it. It is informational: decoding always yields 48 kHz or the
	// [WithRate] rate.
	InputRate int
	// PreSkip is the number of 48 kHz samples dropped from the start.
	PreSkip int
	// Duration is the playing time after pre-skip and end trimming.
	Duration time.Duration
	// Packets is the number of audio packets.
	Packets int
}

// Probe reads the headers and the last granule position of an Ogg Opus file
// without decoding audio. When the file has no granule position (a stream
// cut short), the duration is summed from the packets' headers. Errors are
// the same as [Decode]'s, except for the codec ones. It is safe for
// concurrent use.
func Probe(ogg []byte) (Info, error) {
	s, err := parseStream(ogg)
	if err != nil {
		return Info{}, err
	}
	total := s.last
	if total < 0 {
		total = 0
		for _, p := range s.packets {
			total += int64(packetSamples48(p))
		}
	}
	samples := max(total-int64(s.head.preSkip), 0)
	return Info{
		Channels:  s.head.channels,
		InputRate: int(s.head.inputRate),
		PreSkip:   s.head.preSkip,
		Duration:  time.Duration(samples) * time.Second / 48000,
		Packets:   len(s.packets),
	}, nil
}
