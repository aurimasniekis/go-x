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

// defaultMaxDuration is the default for [WithMaxDuration].
const defaultMaxDuration = 10 * time.Minute

// maxClampDuration is the largest [WithMaxDuration] value that is honored.
const maxClampDuration = 1000 * time.Hour

// samplesFor converts d to samples at rate hz, clamping d.
func samplesFor(d time.Duration, hz int) int64 {
	d = min(d, maxClampDuration)
	return int64(d/time.Second)*int64(hz) + int64(d%time.Second)*int64(hz)/int64(time.Second)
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
// audio than their size suggests. The limit is checked against the
// packets' announced durations before any audio is decoded or allocated, so
// it also bounds memory. The default is ten minutes, far above a voice note;
// raise it for longer recordings. Values beyond about 1000 hours are clamped.
// A non-positive value is [ErrInvalidOption].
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
	cfg := decodeConfig{rate: 48000, maxDur: defaultMaxDuration}
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.err != nil {
		return audio.PCM{}, cfg.err
	}
	s, err := parseStream(ogg, true, samplesFor(cfg.maxDur, 48000))
	if err != nil {
		if errors.Is(err, ErrTooLong) {
			err = fmt.Errorf("%w: more than %v", ErrTooLong, cfg.maxDur)
		}
		return audio.PCM{}, err
	}
	dec, err := newDecoder(cfg.rate, s.head.channels, s.head.gainQ8)
	if err != nil {
		return audio.PCM{}, err
	}
	ch := s.head.channels
	frame := make([]int16, maxFrameSamples*ch)
	// The announced duration is already within the limit. Decoding stops
	// at the granule's end, which is what the output is trimmed to anyway.
	stop := s.samples
	if s.last >= 0 {
		stop = min(stop, s.last)
	}
	target := int(stop * int64(cfg.rate) / 48000)
	out := make([]int16, 0, target+maxFrameSamples)
	for i, p := range s.packets {
		if len(out) >= target {
			break
		}
		n, err := dec.DecodeInt16(p, frame)
		if err != nil {
			return audio.PCM{}, fmt.Errorf("%w: packet %d: %w", ErrInvalidOgg, i, err)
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
// without decoding audio. The duration is the last granule position less
// the pre-skip, but never more than the packets' headers announce, so a
// forged granule can't inflate it; without a granule position it is summed
// from the packets' headers. Like [Decode], Probe needs every page complete
// and checksummed: a file cut short mid-page is [ErrInvalidOgg]. It does not
// enforce a duration limit; use [WithMaxDuration] on Decode for that. Other
// errors are the same as [Decode]'s, except for the codec ones. It is safe for
// concurrent use.
func Probe(ogg []byte) (Info, error) {
	s, err := parseStream(ogg, false, 0)
	if err != nil {
		return Info{}, err
	}
	// The granule is the file's own claim; the packets can't hold more
	// audio than their headers announce, so the smaller one is the duration.
	total := s.samples
	if s.last >= 0 {
		total = min(total, s.last)
	}
	samples := max(total-int64(s.head.preSkip), 0)
	return Info{
		Channels:  s.head.channels,
		InputRate: int(s.head.inputRate),
		PreSkip:   s.head.preSkip,
		Duration:  time.Duration(samples/48000)*time.Second + time.Duration(samples%48000)*time.Second/48000,
		Packets:   s.count,
	}, nil
}
