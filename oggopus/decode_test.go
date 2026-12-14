package oggopus

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
)

// packetModes counts the packets of a file by coding mode: silk, hybrid, celt.
func packetModes(t *testing.T, b []byte) map[string]int {
	t.Helper()
	s, err := parseStream(b, true, 1<<40)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]int{}
	for _, p := range s.packets {
		switch c := p[0] >> 3; {
		case c >= 16:
			m["celt"]++
		case c >= 12:
			m["hybrid"]++
		default:
			m["silk"]++
		}
	}
	return m
}

func TestDecodeFixtures(t *testing.T) {
	t.Parallel()
	// See testdata/README.md. The hashes of the silk, hybrid, f60 and mixed
	// output are those of libopus, sample for sample; celt and f10 differ from
	// libopus by one least significant bit in a few samples, so their hashes
	// are this decoder's own and change only with a deliberate dependency bump.
	tests := []struct {
		file    string
		samples int
		modes   []string
		sha     string
	}{
		{"silk.opus", 144000, []string{"silk"}, "cdcfc0a7f5dd91d87244d77968d4ee635f19d3065749d2d4145e093052999337"},
		{"hybrid.opus", 144000, []string{"hybrid"}, "1cc569acc40f1f0c5fd91e58d01a983126c998b7415f835882ddbeef3518cd60"},
		{"celt.opus", 144000, []string{"celt"}, "d892f7904b1857ff09a0f8676ec97878054c98facb34d2efc85196ba2c29da06"},
		{"f60.opus", 144000, []string{"silk", "hybrid"}, "be85d3b0cd02998950f7e16a50ef139dede187b15cc64fbf13a0bc6fbf756ca5"},
		{"f10.opus", 144000, []string{"celt"}, "8d8dc07d42fbe1d9da715898f7ab34aad5b8f13bc9d3845b6b846b45a4f62273"},
		{"mixed.opus", 240000, []string{"silk", "hybrid"}, "f714c4b9d70a47f38fd36958353fda60d26f227cc3fccb49e30207458d08f43a"},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			t.Parallel()
			b := readFixture(t, tt.file)
			modes := packetModes(t, b)
			for _, m := range tt.modes {
				if modes[m] == 0 {
					t.Errorf("fixture has no %s packets: %v", m, modes)
				}
			}
			pcm, err := Decode(b)
			if err != nil {
				t.Fatal(err)
			}
			if pcm.Rate != 48000 || len(pcm.Samples) != tt.samples {
				t.Fatalf("got %d samples at %d Hz, want %d at 48000", len(pcm.Samples), pcm.Rate, tt.samples)
			}
			sum := sha256.Sum256(pcm.Bytes())
			if got := hex.EncodeToString(sum[:]); got != tt.sha {
				t.Errorf("sha256 = %s, want %s", got, tt.sha)
			}
			if pcm.Level() < 0.01 {
				t.Errorf("level %.4f: decoded audio is near silent", pcm.Level())
			}
			info, err := Probe(b)
			if err != nil {
				t.Fatal(err)
			}
			if info.Duration != pcm.Duration() || info.Channels != 1 {
				t.Errorf("Probe = %+v, want duration %v mono", info, pcm.Duration())
			}
		})
	}
}

func TestDecodeStereoDownmix(t *testing.T) {
	t.Parallel()
	b := readFixture(t, "stereo.opus")
	pcm, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(pcm.Samples) != 144000 || pcm.Level() < 0.01 {
		t.Fatalf("got %d samples, level %.4f", len(pcm.Samples), pcm.Level())
	}
	info, err := Probe(b)
	if err != nil || info.Channels != 2 {
		t.Fatalf("Probe = %+v, %v", info, err)
	}
	// The stereo fixture is a dual-mono copy of the speech, so its downmix is
	// the speech itself.
	mono, err := Decode(readFixture(t, "hybrid.opus"))
	if err != nil {
		t.Fatal(err)
	}
	if c := correlation(pcm.Samples, mono.Samples); c < 0.9 {
		t.Errorf("downmix correlates %.3f with the mono speech, want >= 0.9", c)
	}
}

func TestDecodeWithRate(t *testing.T) {
	t.Parallel()
	b := readFixture(t, "hybrid.opus")
	full, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, rate := range []int{8000, 12000, 16000, 24000} {
		pcm, err := Decode(b, WithRate(rate))
		if err != nil {
			t.Fatalf("rate %d: %v", rate, err)
		}
		want := len(full.Samples) * rate / 48000
		if pcm.Rate != rate || len(pcm.Samples) != want {
			t.Errorf("rate %d: got %d samples at %d Hz, want %d", rate, len(pcm.Samples), pcm.Rate, want)
		}
		// Compare against the 48 kHz decode brought to the same rate.
		if c := correlation(pcm.Samples, full.Resample(rate).Samples); c < 0.9 {
			t.Errorf("rate %d: correlation with the 48 kHz decode %.3f", rate, c)
		}
	}
}

func TestDecodeOptionErrors(t *testing.T) {
	t.Parallel()
	b := readFixture(t, "silk.opus")
	for name, opt := range map[string]DecodeOption{
		"rate":         WithRate(44100),
		"zero max":     WithMaxDuration(0),
		"negative max": WithMaxDuration(-time.Second),
	} {
		if _, err := Decode(b, opt); !errors.Is(err, ErrInvalidOption) {
			t.Errorf("%s: err = %v, want ErrInvalidOption", name, err)
		}
	}
}

func TestDecodeTooLong(t *testing.T) {
	t.Parallel()
	_, err := Decode(readFixture(t, "silk.opus"), WithMaxDuration(time.Second))
	if !errors.Is(err, ErrTooLong) {
		t.Fatalf("err = %v, want ErrTooLong", err)
	}
	if _, err := Decode(readFixture(t, "silk.opus"), WithMaxDuration(4*time.Second)); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeErrors(t *testing.T) {
	t.Parallel()
	good := readFixture(t, "hybrid.opus")
	flip := func(off int) []byte {
		b := append([]byte(nil), good...)
		b[off] ^= 0xFF
		return b
	}
	tests := []struct {
		name string
		in   []byte
		want error
	}{
		{"nil", nil, ErrNotOpus},
		{"garbage", []byte("not an ogg file at all, just text"), ErrInvalidOgg},
		{"truncated header", good[:20], ErrInvalidOgg},
		{"truncated page", good[:len(good)-5], ErrInvalidOgg},
		{"bad crc", flip(len(good) / 2), ErrInvalidOgg},
		{"bad version", flip(4), ErrInvalidOgg},
		{"only head page", good[:firstPageLen(t, good)], ErrInvalidOgg},
		{"vorbis", oggPage(flagBOS, 0, 7, 0, []byte("\x01vorbis....")), ErrNotOpus},
		{"multichannel", oggPage(flagBOS, 0, 7, 0, headBytes(3, 0)), ErrUnsupported},
		{"mapping family", oggPage(flagBOS, 0, 7, 0, headBytes(1, 1)), ErrUnsupported},
		{"zero channels", oggPage(flagBOS, 0, 7, 0, headBytes(0, 0)), ErrInvalidOgg},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := Decode(tt.in); !errors.Is(err, tt.want) {
				t.Errorf("Decode err = %v, want %v", err, tt.want)
			}
			if _, err := Probe(tt.in); !errors.Is(err, tt.want) {
				t.Errorf("Probe err = %v, want %v", err, tt.want)
			}
		})
	}
}

func firstPageLen(t *testing.T, b []byte) int {
	t.Helper()
	_, n, err := parsePage(b)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func oggPage(flags byte, granule int64, serial, seq uint32, pkt []byte) []byte {
	return appendPage(nil, flags, granule, serial, seq, [][]byte{pkt})
}

func headBytes(channels, family byte) []byte {
	h := appendHead(nil, 312, 48000)
	h[9], h[18] = channels, family
	return h
}

// A file whose granule positions are all -1 (a stream cut short) decodes to
// every packet, and Probe sums the durations from the packet headers.
func TestNoGranule(t *testing.T) {
	t.Parallel()
	good := readFixture(t, "silk.opus")
	var out []byte
	for i, pg := range pages(t, good) {
		var pkts [][]byte
		var asm assembler
		pkts, err := asm.add(pg)
		if err != nil {
			t.Fatal(err)
		}
		g := int64(-1)
		if i < 2 {
			g = 0
		}
		out = appendPage(out, pg.flags&^flagEOS, g, pg.serial, pg.seq, pkts)
	}
	pcm, err := Decode(out)
	if err != nil {
		t.Fatal(err)
	}
	info, err := Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if want := 151 * 960; len(pcm.Samples) != want-312 {
		t.Errorf("got %d samples, want %d", len(pcm.Samples), want-312)
	}
	if info.Duration != time.Duration(151*960-312)*time.Second/48000 {
		t.Errorf("Probe duration %v", info.Duration)
	}
}

func TestDecodeSkipsForeignStreams(t *testing.T) {
	t.Parallel()
	good := readFixture(t, "silk.opus")
	foreign := appendPage(nil, flagBOS, 0, 99, 0, [][]byte{[]byte("\x01vorbis-ish")})
	mid := append([]byte(nil), foreign...)
	pgs := pages(t, good)
	// Interleave a foreign page after the first Opus page, then append a
	// chained stream that must be ignored.
	first := firstPageLen(t, good)
	file := append(append(append([]byte(nil), good[:first]...), mid...), good[first:]...)
	file = append(file, good...)
	pcm, err := Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := Decode(good)
	if len(pcm.Samples) != len(ref.Samples) || len(pgs) < 3 {
		t.Fatalf("got %d samples, want %d", len(pcm.Samples), len(ref.Samples))
	}
}

func TestDecodeEmptyFile(t *testing.T) {
	t.Parallel()
	b, err := Encode(audio.PCM{Rate: 48000})
	if err != nil {
		t.Fatal(err)
	}
	pcm, err := Decode(b)
	if err != nil || len(pcm.Samples) != 0 || pcm.Rate != 48000 {
		t.Fatalf("Decode = %+v, %v", pcm, err)
	}
}
