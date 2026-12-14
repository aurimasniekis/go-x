package oggopus

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math"

	"github.com/thesyncim/gopus"

	"github.com/aurimasniekis/go-x/audio"
)

const (
	defaultBitrate = 32000
	// packetsPerPage is about one second of 20 ms packets.
	packetsPerPage = 50
	// maxPacketOut is the encoder's packet budget in bytes.
	maxPacketOut = 4000
)

type encodeConfig struct {
	bitrate    int
	complexity int
	serial     uint32
	hasSerial  bool
	err        error
}

// EncodeOption configures [Encode] and [EncodeVoiceNote].
type EncodeOption func(*encodeConfig)

// WithBitrate sets the target bitrate in bits per second, from 6000 to
// 510000; the encoder uses variable bitrate around it. Anything else is
// [ErrInvalidOption]. The default is 32000, which is what Telegram clients use.
func WithBitrate(bps int) EncodeOption {
	return func(c *encodeConfig) {
		if bps < 6000 || bps > 510000 {
			c.err = errors.Join(c.err, fmt.Errorf("%w: bitrate %d outside 6000..510000", ErrInvalidOption, bps))
			return
		}
		c.bitrate = bps
	}
}

// WithComplexity sets the encoder effort from 0 (fastest) to 10 (best
// quality); anything else is [ErrInvalidOption]. The default is 10.
func WithComplexity(c int) EncodeOption {
	return func(cfg *encodeConfig) {
		if c < 0 || c > 10 {
			cfg.err = errors.Join(cfg.err, fmt.Errorf("%w: complexity %d outside 0..10", ErrInvalidOption, c))
			return
		}
		cfg.complexity = c
	}
}

// WithSerial sets the Ogg stream serial number. The default is the CRC-32 of
// the samples, so the same input always gives the same file.
func WithSerial(s uint32) EncodeOption {
	return func(c *encodeConfig) { c.serial, c.hasSerial = s, true }
}

// Encode encodes mono PCM as an Ogg Opus file: VoIP mode, 20 ms packets,
// variable bitrate around 32 kb/s, a correct OpusHead and OpusTags, pre-skip
// and granule positions so players report the exact duration.
//
// PCM at 8, 12, 16, 24 or 48 kHz goes to the encoder as is; any other rate is
// resampled to 48 kHz with [audio.PCM.Resample]. Empty PCM gives a valid file
// of zero length. The output is deterministic. It returns [ErrInvalidOption]
// for a non-positive PCM rate or an invalid option. It is safe for concurrent
// use.
func Encode(pcm audio.PCM, opts ...EncodeOption) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("oggopus: encoder failure: %v", r) //nolint:err113 // r is the recovered panic value
		}
	}()
	cfg := encodeConfig{bitrate: defaultBitrate, complexity: 10}
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.err != nil {
		return nil, cfg.err
	}
	if pcm.Rate <= 0 {
		return nil, fmt.Errorf("%w: pcm rate %d", ErrInvalidOption, pcm.Rate)
	}
	inputRate := pcm.Rate
	if !isNativeRate(pcm.Rate) {
		pcm = pcm.Resample(48000)
	}
	if !cfg.hasSerial {
		cfg.serial = sampleChecksum(pcm.Samples)
	}
	rate := pcm.Rate
	enc, err := gopus.NewEncoder(gopus.EncoderConfig{SampleRate: rate, Channels: 1, Application: gopus.ApplicationVoIP})
	if err != nil {
		return nil, fmt.Errorf("oggopus: encoder: %w", err)
	}
	frame := rate / 50
	if err := errors.Join(
		enc.SetFrameSize(frame),
		enc.SetBitrate(cfg.bitrate),
		enc.SetComplexity(cfg.complexity),
		enc.SetBitrateMode(gopus.BitrateModeVBR),
	); err != nil {
		return nil, fmt.Errorf("oggopus: encoder: %w", err)
	}
	lookahead := enc.Lookahead()
	preSkip := lookahead * 48000 / rate
	n := len(pcm.Samples)
	frames := max((n+lookahead+frame-1)/frame, 1)
	padded := make([]int16, frames*frame)
	copy(padded, pcm.Samples)

	var buf bytes.Buffer
	var seq uint32
	page := func(flags byte, granule int64, pkts [][]byte) {
		buf.Write(appendPage(nil, flags, granule, cfg.serial, seq, pkts))
		seq++
	}
	page(flagBOS, 0, [][]byte{appendHead(nil, preSkip, inputRate)})
	page(0, 0, [][]byte{appendTags(nil)})

	final := int64(preSkip) + int64(n)*int64(48000/rate)
	var (
		batch    [][]byte
		segments int
	)
	flush := func(last bool, done int) {
		flags := byte(0)
		granule := int64(done) * 960
		if last {
			flags, granule = flagEOS, final
		}
		page(flags, granule, batch)
		batch, segments = batch[:0], 0
	}
	for i := range frames {
		pkt := make([]byte, maxPacketOut)
		m, err := enc.EncodeInt16(padded[i*frame:(i+1)*frame], pkt)
		if err != nil {
			return nil, fmt.Errorf("oggopus: encode frame %d: %w", i, err)
		}
		pkt = pkt[:m]
		if segments+segmentsFor(m) > maxSegments || len(batch) == packetsPerPage {
			flush(false, i)
		}
		batch = append(batch, pkt)
		segments += segmentsFor(m)
	}
	flush(true, frames)
	return buf.Bytes(), nil
}

// sampleChecksum is the default stream serial: a CRC-32 of the samples.
func sampleChecksum(s []int16) uint32 {
	var sum uint32
	var b [1024]byte
	for len(s) > 0 {
		k := min(len(s), len(b)/2)
		for i, v := range s[:k] {
			binary.LittleEndian.PutUint16(b[2*i:], uint16(v))
		}
		sum = crc32.Update(sum, crc32.IEEETable, b[:2*k])
		s = s[k:]
	}
	return sum
}

// VoiceNote is everything Telegram's sendVoice needs to show a voice note.
type VoiceNote struct {
	// OGG is the Ogg Opus file.
	OGG []byte
	// Duration is the length in whole seconds, rounded up, at least 1.
	Duration int
	// Waveform is the packed 100-bar waveform, see [Waveform].
	Waveform []byte
}

// VoiceNoteBars is the number of waveform bars [EncodeVoiceNote] produces,
// the count Telegram's own apps use.
const VoiceNoteBars = 100

// EncodeVoiceNote encodes pcm for Telegram: the Ogg Opus file with
// [Encode], its duration in seconds rounded up (at least 1) and a
// [VoiceNoteBars]-bar waveform of the input. It accepts the same options and
// returns the same errors as [Encode].
func EncodeVoiceNote(pcm audio.PCM, opts ...EncodeOption) (VoiceNote, error) {
	ogg, err := Encode(pcm, opts...)
	if err != nil {
		return VoiceNote{}, err
	}
	secs := int(math.Ceil(float64(len(pcm.Samples)) / float64(pcm.Rate)))
	return VoiceNote{OGG: ogg, Duration: max(secs, 1), Waveform: Waveform(pcm, VoiceNoteBars)}, nil
}
