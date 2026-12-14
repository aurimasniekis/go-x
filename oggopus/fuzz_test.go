package oggopus

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
)

// refit rewrites every page's CRC so that mutated bytes reach the packet
// parser and the codec instead of failing the checksum.
func refit(b []byte) []byte {
	out := append([]byte(nil), b...)
	for off := 0; off+pageHeaderLen <= len(out) && string(out[off:off+4]) == "OggS"; {
		nseg := int(out[off+26])
		if off+pageHeaderLen+nseg > len(out) {
			break
		}
		total := pageHeaderLen + nseg
		for _, l := range out[off+pageHeaderLen : off+pageHeaderLen+nseg] {
			total += int(l)
		}
		if off+total > len(out) {
			break
		}
		copy(out[off+22:off+26], []byte{0, 0, 0, 0})
		c := oggCRC(out[off : off+total])
		out[off+22], out[off+23], out[off+24], out[off+25] = byte(c), byte(c>>8), byte(c>>16), byte(c>>24)
		off += total
	}
	return out
}

func FuzzDecode(f *testing.F) {
	for _, name := range []string{"silk.opus", "hybrid.opus", "celt.opus", "f60.opus", "f10.opus", "stereo.opus", "mixed.opus"} {
		b := readFixture(f, name)
		// Small prefixes keep the corpus quick: headers plus a few packets.
		n := min(len(b), 3000)
		f.Add(b[:n])
		f.Add(refit(b[:n]))
		f.Add(b[:40])
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, in := range [][]byte{data, refit(data)} {
			pcm, err := Decode(in, WithMaxDuration(10*time.Second), WithRate(16000))
			if err == nil && pcm.Rate != 16000 {
				t.Fatalf("rate %d", pcm.Rate)
			}
			_, _ = Probe(in)
		}
	})
}

func FuzzPages(f *testing.F) {
	f.Add(readFixture(f, "silk.opus")[:2000])
	f.Add(rawPage(flagContinued, 5, []byte{255, 3, 0}, make([]byte, 258)))
	f.Fuzz(func(t *testing.T, data []byte) {
		var asm assembler
		for len(data) > 0 {
			pg, n, err := parsePage(refit(data))
			if err != nil {
				return
			}
			if n > len(data) || n < pageHeaderLen {
				t.Fatalf("page length %d of %d", n, len(data))
			}
			if _, err := asm.add(pg); err != nil {
				return
			}
			data = data[n:]
		}
	})
}

func FuzzWaveform(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4}, 10)
	f.Fuzz(func(t *testing.T, raw []byte, bars int) {
		bars %= 1001
		pcm := audio.FromBytes(16000, raw)
		w := Waveform(pcm, bars)
		if bars < 1 {
			if w != nil {
				t.Fatal("expected nil")
			}
			return
		}
		if len(w) != (bars*5+7)/8 {
			t.Fatalf("%d bytes for %d bars", len(w), bars)
		}
		for _, v := range UnpackWaveform(w) {
			if v > 31 {
				t.Fatalf("level %d", v)
			}
		}
	})
}
