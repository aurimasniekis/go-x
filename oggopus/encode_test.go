package oggopus

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
)

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	for _, rate := range []int{8000, 16000, 22050, 24000, 44100, 48000} {
		t.Run(strconv.Itoa(rate), func(t *testing.T) {
			t.Parallel()
			in := speechLike(rate, 6)
			b, err := Encode(in)
			if err != nil {
				t.Fatal(err)
			}
			info, err := Probe(b)
			if err != nil {
				t.Fatal(err)
			}
			out, err := Decode(b, WithRate(decodeRateFor(rate)))
			if err != nil {
				t.Fatal(err)
			}
			// Duration survives to within one 20 ms packet (it is in fact exact
			// to a sample before any rate conversion).
			if d := info.Duration - in.Duration(); d < -time.Millisecond || d > 20*time.Millisecond {
				t.Errorf("Probe duration %v, input %v", info.Duration, in.Duration())
			}
			if d := out.Duration() - in.Duration(); d < -time.Millisecond || d > time.Millisecond {
				t.Errorf("decoded duration %v, input %v", out.Duration(), in.Duration())
			}
			ref := in.Resample(out.Rate)
			if c := correlation(ref.Samples, out.Samples); c < 0.85 {
				t.Errorf("correlation %.3f, want >= 0.85", c)
			}
			if c := envelopeCorrelation(ref.Samples, out.Samples, out.Rate); c < 0.95 {
				t.Errorf("envelope correlation %.3f, want >= 0.95", c)
			}
			if lv, want := out.Level(), ref.Level(); lv < want*0.7 || lv > want*1.3 {
				t.Errorf("level %.4f, input %.4f", lv, want)
			}
		})
	}
}

// decodeRateFor picks the decode rate closest to the input rate that the
// codec supports, so the comparison needs no resampling of the output.
func decodeRateFor(rate int) int {
	if isNativeRate(rate) {
		return rate
	}
	return 48000
}

func TestEncodeStructure(t *testing.T) {
	t.Parallel()
	in := speechLike(48000, 3.01)
	b, err := Encode(in, WithSerial(0xCAFE))
	if err != nil {
		t.Fatal(err)
	}
	pgs := pages(t, b)
	if len(pgs) < 4 {
		t.Fatalf("%d pages", len(pgs))
	}
	head, tags := pgs[0], pgs[1]
	if head.flags != flagBOS || head.granule != 0 || tags.flags != 0 || tags.granule != 0 {
		t.Errorf("header pages: %+v %+v", head, tags)
	}
	wantHead := []byte("OpusHead\x01\x01\x38\x01\x80\xbb\x00\x00\x00\x00\x00")
	if !bytes.Equal(head.body, wantHead) {
		t.Errorf("OpusHead = %x, want %x", head.body, wantHead)
	}
	wantTags := append([]byte("OpusTags\x0c\x00\x00\x00go-x oggopus"), 0, 0, 0, 0)
	if !bytes.Equal(tags.body, wantTags) {
		t.Errorf("OpusTags = %q", tags.body)
	}
	last := pgs[len(pgs)-1]
	if last.flags&flagEOS == 0 {
		t.Error("last page lacks EOS")
	}
	if want := int64(312 + len(in.Samples)); last.granule != want {
		t.Errorf("final granule %d, want %d", last.granule, want)
	}
	var prev int64
	packets := 0
	for i, pg := range pgs {
		if pg.serial != 0xCAFE || pg.seq != uint32(i) {
			t.Errorf("page %d: serial %#x seq %d", i, pg.serial, pg.seq)
		}
		if i > 1 {
			if pg.flags&flagBOS != 0 || (i < len(pgs)-1 && pg.flags&flagEOS != 0) {
				t.Errorf("page %d flags %#x", i, pg.flags)
			}
			if pg.granule <= prev {
				t.Errorf("page %d granule %d not above %d", i, pg.granule, prev)
			}
			prev = pg.granule
			var asm assembler
			pkts, err := asm.add(pg)
			if err != nil {
				t.Fatal(err)
			}
			packets += len(pkts)
			if i < len(pgs)-1 && pg.granule != int64(packets)*960 {
				t.Errorf("page %d granule %d, want %d", i, pg.granule, packets*960)
			}
		}
	}
	if want := (len(in.Samples) + 312 + 959) / 960; packets != want {
		t.Errorf("%d packets, want %d", packets, want)
	}
	info, err := Probe(b)
	if err != nil {
		t.Fatal(err)
	}
	if info.PreSkip != 312 || info.InputRate != 48000 || info.Channels != 1 || info.Packets != packets {
		t.Errorf("Probe = %+v", info)
	}
	// Every packet is 20 ms of VoIP audio.
	s, _ := parseStream(b, true, 1<<40)
	for i, p := range s.packets {
		if got := packetSamples48(p); got != 960 {
			t.Fatalf("packet %d is %d samples", i, got)
		}
	}
}

func TestEncodeInputRateRecorded(t *testing.T) {
	t.Parallel()
	b, err := Encode(speechLike(22050, 1))
	if err != nil {
		t.Fatal(err)
	}
	info, err := Probe(b)
	if err != nil || info.InputRate != 22050 {
		t.Fatalf("Probe = %+v, %v", info, err)
	}
	// 22.05 kHz is resampled, so the encoder ran at 48 kHz.
	if info.PreSkip != 312 {
		t.Errorf("pre-skip %d, want 312", info.PreSkip)
	}
	b, err = Encode(speechLike(16000, 1))
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := Probe(b); info.PreSkip != 312 || info.Duration != time.Second {
		t.Errorf("16 kHz Probe = %+v", info)
	}
}

func TestEncodeEmptyAndShort(t *testing.T) {
	t.Parallel()
	for _, n := range []int{0, 1, 100, 959, 960, 961} {
		in := audio.PCM{Rate: 48000, Samples: make([]int16, n)}
		for i := range in.Samples {
			in.Samples[i] = int16(i * 7)
		}
		b, err := Encode(in)
		if err != nil {
			t.Fatalf("n=%d: %v", n, err)
		}
		out, err := Decode(b)
		if err != nil || len(out.Samples) != n {
			t.Fatalf("n=%d: decoded %d samples, %v", n, len(out.Samples), err)
		}
	}
	b, err := Encode(audio.PCM{Rate: 16000})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := Decode(b); err != nil || len(out.Samples) != 0 {
		t.Fatalf("empty: %d samples, %v", len(out.Samples), err)
	}
}

func TestEncodeBitrate(t *testing.T) {
	t.Parallel()
	in := speechLike(48000, 10)
	for _, bps := range []int{16000, 32000, 48000} {
		b, err := Encode(in, WithBitrate(bps))
		if err != nil {
			t.Fatal(err)
		}
		got := float64(len(b)) * 8 / in.Duration().Seconds()
		// VBR on speech with pauses may undershoot a high target.
		if got < float64(bps)*0.7 && bps <= 32000 || got > float64(bps)*1.2 {
			t.Errorf("bitrate %d: file is %.0f b/s", bps, got)
		}
	}
}

func TestEncodeDeterministic(t *testing.T) {
	t.Parallel()
	in := speechLike(48000, 1)
	a, err := Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Encode(in)
	if !bytes.Equal(a, b) {
		t.Error("two encodes of the same input differ")
	}
	c, _ := Encode(in, WithSerial(1))
	if bytes.Equal(a, c) {
		t.Error("WithSerial changed nothing")
	}
}

func TestEncodeOptionErrors(t *testing.T) {
	t.Parallel()
	in := speechLike(48000, 0.1)
	for name, opt := range map[string]EncodeOption{
		"bitrate low":     WithBitrate(100),
		"bitrate high":    WithBitrate(1_000_000),
		"complexity low":  WithComplexity(-1),
		"complexity high": WithComplexity(11),
	} {
		if _, err := Encode(in, opt); !errors.Is(err, ErrInvalidOption) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := Encode(audio.PCM{Rate: 0, Samples: []int16{1}}); !errors.Is(err, ErrInvalidOption) {
		t.Errorf("zero rate: err = %v", err)
	}
	if _, err := Encode(in, WithComplexity(0)); err != nil {
		t.Errorf("complexity 0: %v", err)
	}
}

func TestEncodeLoudAndSilent(t *testing.T) {
	t.Parallel()
	loud := audio.PCM{Rate: 48000, Samples: make([]int16, 48000)}
	for i := range loud.Samples {
		loud.Samples[i] = int16(32767 * math.Copysign(1, math.Sin(float64(i)/20)))
	}
	for name, in := range map[string]audio.PCM{"loud": loud, "silent": {Rate: 48000, Samples: make([]int16, 48000)}} {
		b, err := Encode(in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, err := Decode(b)
		if err != nil || len(out.Samples) != len(in.Samples) {
			t.Fatalf("%s: %d samples, %v", name, len(out.Samples), err)
		}
	}
}

func TestPagesStayWithinSegmentLimit(t *testing.T) {
	t.Parallel()
	// Noise at a high bitrate makes large packets; pages must still be valid.
	in := audio.PCM{Rate: 48000, Samples: make([]int16, 48000*3)}
	var x uint32 = 1
	for i := range in.Samples {
		x = x*1664525 + 1013904223
		in.Samples[i] = int16(x >> 17)
	}
	b, err := Encode(in, WithBitrate(510000))
	if err != nil {
		t.Fatal(err)
	}
	for i, pg := range pages(t, b) {
		if len(pg.lacing) > maxSegments {
			t.Errorf("page %d has %d segments", i, len(pg.lacing))
		}
	}
	if out, err := Decode(b); err != nil || len(out.Samples) != len(in.Samples) {
		t.Fatalf("decoded %d samples, %v", len(out.Samples), err)
	}
}

func TestEncodeVoiceNote(t *testing.T) {
	t.Parallel()
	in := speechLike(16000, 2.3)
	vn, err := EncodeVoiceNote(in)
	if err != nil {
		t.Fatal(err)
	}
	if vn.Duration != 3 || len(vn.Waveform) != 63 || len(vn.OGG) == 0 {
		t.Errorf("duration %d, waveform %d bytes, ogg %d bytes", vn.Duration, len(vn.Waveform), len(vn.OGG))
	}
	if !bytes.Equal(vn.Waveform, Waveform(in, 100)) {
		t.Error("waveform differs from Waveform(pcm, 100)")
	}
	tiny, err := EncodeVoiceNote(audio.PCM{Rate: 16000, Samples: make([]int16, 10)})
	if err != nil || tiny.Duration != 1 {
		t.Errorf("tiny: duration %d, %v", tiny.Duration, err)
	}
	if _, err := EncodeVoiceNote(in, WithBitrate(1)); !errors.Is(err, ErrInvalidOption) {
		t.Errorf("err = %v", err)
	}
	if _, err := EncodeVoiceNote(audio.PCM{}); !errors.Is(err, ErrInvalidOption) {
		t.Errorf("zero PCM: err = %v", err)
	}
}

func TestOutputGainApplied(t *testing.T) {
	t.Parallel()
	b := readFixture(t, "hybrid.opus")
	base, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	// Rewrite the OpusHead with +6 dB (1536 in Q7.8) and fix the CRC.
	pgs := pages(t, b)
	head := append([]byte(nil), pgs[0].body...)
	binary.LittleEndian.PutUint16(head[16:], 1536)
	var out []byte
	out = appendPage(out, pgs[0].flags, pgs[0].granule, pgs[0].serial, pgs[0].seq, [][]byte{head})
	out = append(out, b[firstPageLen(t, b):]...)
	loud, err := Decode(out)
	if err != nil {
		t.Fatal(err)
	}
	if r := loud.Level() / base.Level(); r < 1.9 || r > 2.1 {
		t.Errorf("gain ratio %.2f, want about 2", r)
	}
}
