package oggopus

import (
	"bytes"
	"testing"

	"github.com/aurimasniekis/go-x/audio"
)

func TestWaveformVectors(t *testing.T) {
	t.Parallel()
	pcm := func(samples ...int16) audio.PCM { return audio.PCM{Rate: 16000, Samples: samples} }
	t.Run("full scale", func(t *testing.T) {
		t.Parallel()
		s := make([]int16, 1000)
		for i := range s {
			s[i] = 32767
		}
		got := Waveform(pcm(s...), 100)
		want := append(bytes.Repeat([]byte{0xFF}, 62), 0x0F)
		if !bytes.Equal(got, want) {
			t.Errorf("got %x", got)
		}
	})
	t.Run("single spike", func(t *testing.T) {
		t.Parallel()
		s := make([]int16, 1000)
		s[0] = -1234
		got := UnpackWaveform(Waveform(pcm(s...), 100))
		if got[0] != 31 {
			t.Errorf("first level %d, want 31", got[0])
		}
		for i, v := range got[1:100] {
			if v != 0 {
				t.Errorf("level %d = %d, want 0", i+1, v)
			}
		}
	})
	t.Run("silence", func(t *testing.T) {
		t.Parallel()
		if got := Waveform(pcm(make([]int16, 500)...), 100); !bytes.Equal(got, make([]byte, 63)) {
			t.Errorf("got %x", got)
		}
		if got := Waveform(audio.PCM{}, 100); !bytes.Equal(got, make([]byte, 63)) {
			t.Errorf("empty: got %x", got)
		}
	})
	t.Run("hand packed", func(t *testing.T) {
		t.Parallel()
		// Eight bars scale against the loudest (31000 is level 31, so each
		// 1000 is level 1) and pack LSB first: value i at bit 5*i.
		peaks := []int16{0, 1000, 2000, 3000, 4000, 5000, 6000, 31000}
		s := make([]int16, 0, 80)
		for _, p := range peaks {
			for range 10 {
				s = append(s, p)
			}
		}
		levels := UnpackWaveform(Waveform(pcm(s...), 8))[:8]
		want := []byte{0, 1, 2, 3, 4, 5, 6, 31}
		if !bytes.Equal(levels, want) {
			t.Fatalf("levels %v, want %v", levels, want)
		}
		var bits uint64
		for i, v := range want {
			bits |= uint64(v) << (5 * i)
		}
		wantBytes := []byte{byte(bits), byte(bits >> 8), byte(bits >> 16), byte(bits >> 24), byte(bits >> 32)}
		if got := Waveform(pcm(s...), 8); !bytes.Equal(got, wantBytes) {
			t.Errorf("packed %x, want %x", got, wantBytes)
		}
	})
	t.Run("levels 0..31 repeating", func(t *testing.T) {
		t.Parallel()
		// Hand-packed Telegram bytes for levels 0,1,2,...,15: five bits each,
		// least significant bit first.
		levels := make([]byte, 16)
		for i := range levels {
			levels[i] = byte(i)
		}
		var bits uint
		var out []byte
		n := 0
		for _, v := range levels {
			bits |= uint(v) << n
			n += 5
			for n >= 8 {
				out = append(out, byte(bits))
				bits >>= 8
				n -= 8
			}
		}
		if got := UnpackWaveform(out); !bytes.Equal(got[:16], levels) {
			t.Errorf("unpacked %v", got)
		}
		if out[0] != 0x20 || out[1] != 0x88 {
			t.Errorf("first bytes %x", out[:2])
		}
	})
}

func TestWaveformEdgeCases(t *testing.T) {
	t.Parallel()
	if Waveform(audio.PCM{Samples: []int16{1}}, 0) != nil || Waveform(audio.PCM{}, -3) != nil {
		t.Error("non-positive bars should give nil")
	}
	if got := Waveform(audio.PCM{Samples: []int16{100}}, 1000); len(got) != 625 {
		t.Errorf("1000 bars gave %d bytes, want 625", len(got))
	}
	if got := Waveform(audio.PCM{Samples: []int16{100}}, 1<<20); len(got) != (1<<16*5+7)/8 {
		t.Errorf("bars were not capped: %d bytes", len(got))
	}
	if got := Waveform(audio.PCM{Samples: []int16{-32768}}, 2); UnpackWaveform(got)[1] != 31 {
		t.Errorf("most negative sample: %x", got)
	}
}

func TestWaveformRoundTrip(t *testing.T) {
	t.Parallel()
	pcm := speechLike(16000, 3)
	for _, bars := range []int{1, 7, 64, 100, 101} {
		packed := Waveform(pcm, bars)
		if len(packed) != (bars*5+7)/8 {
			t.Fatalf("bars %d: %d bytes", bars, len(packed))
		}
		levels := UnpackWaveform(packed)
		var loudest byte
		for i, v := range levels {
			if v > 31 {
				t.Fatalf("level %d = %d", i, v)
			}
			if i < bars && v > loudest {
				loudest = v
			}
		}
		if loudest != 31 {
			t.Errorf("bars %d: loudest bar scaled to %d, want 31", bars, loudest)
		}
		// Re-pack: the first bars levels survive unchanged.
		var bits uint
		var n int
		var again []byte
		for _, v := range levels[:bars] {
			bits |= uint(v) << n
			n += 5
			for n >= 8 {
				again = append(again, byte(bits))
				bits >>= 8
				n -= 8
			}
		}
		if n > 0 {
			again = append(again, byte(bits))
		}
		if !bytes.Equal(again, packed) {
			t.Errorf("bars %d: repack differs", bars)
		}
	}
}
