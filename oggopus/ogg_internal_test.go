package oggopus

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestCRCKnownVectors(t *testing.T) {
	t.Parallel()
	// The CRC of "123456789" with this polynomial and no reflection or final
	// XOR is the CRC-32/BZIP2-without-inversion check value.
	if got := oggCRC([]byte("123456789")); got != 0x89A1897F {
		t.Errorf("oggCRC = %#x, want 0x89a1897f", got)
	}
	// Every page of every fixture written by libopus tooling verifies.
	for _, f := range []string{"silk.opus", "hybrid.opus", "celt.opus", "stereo.opus"} {
		b := readFixture(t, f)
		if n := len(pages(t, b)); n < 3 {
			t.Errorf("%s: %d pages", f, n)
		}
	}
}

func TestAppendPageLacing(t *testing.T) {
	t.Parallel()
	for _, size := range []int{0, 1, 254, 255, 256, 509, 510, 511, 1275} {
		pkt := bytes.Repeat([]byte{7}, size)
		b := appendPage(nil, 0, 960, 1, 2, [][]byte{pkt, {1, 2, 3}})
		pg, n, err := parsePage(b)
		if err != nil || n != len(b) {
			t.Fatalf("size %d: %v (%d of %d)", size, err, n, len(b))
		}
		if want := segmentsFor(size) + 1; len(pg.lacing) != want {
			t.Errorf("size %d: %d segments, want %d", size, len(pg.lacing), want)
		}
		var asm assembler
		got, err := asm.add(pg)
		if size == 0 { // empty packets are dropped
			got = append([][]byte{pkt}, got...)
		}
		if err != nil || len(got) != 2 || !bytes.Equal(got[0], pkt) || !bytes.Equal(got[1], []byte{1, 2, 3}) {
			t.Errorf("size %d: reassembled %d packets, err %v", size, len(got), err)
		}
		if pg.granule != 960 || pg.serial != 1 || pg.seq != 2 {
			t.Errorf("size %d: header fields %+v", size, pg)
		}
	}
}

// rawPage builds a page by hand, so continuation can be tested.
func rawPage(flags byte, granule int64, lacing []byte, body []byte) []byte {
	b := []byte("OggS\x00")
	b = append(b, flags)
	b = binary.LittleEndian.AppendUint64(b, uint64(granule))
	b = append(b, 9, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, byte(len(lacing)))
	b = append(b, lacing...)
	b = append(b, body...)
	binary.LittleEndian.PutUint32(b[22:], oggCRC(b))
	return b
}

func TestAssemblerContinuation(t *testing.T) {
	t.Parallel()
	pkt := bytes.Repeat([]byte{5}, 600)
	// 600 bytes laced as 255+255+90, split over two pages.
	p1 := rawPage(0, -1, []byte{255, 255}, pkt[:510])
	p2 := rawPage(flagContinued, 100, []byte{90, 2}, append(append([]byte(nil), pkt[510:]...), 8, 9))
	var asm assembler
	var got [][]byte
	for _, raw := range [][]byte{p1, p2} {
		pg, _, err := parsePage(raw)
		if err != nil {
			t.Fatal(err)
		}
		out, err := asm.add(pg)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, out...)
	}
	if len(got) != 2 || !bytes.Equal(got[0], pkt) || !bytes.Equal(got[1], []byte{8, 9}) {
		t.Fatalf("got %d packets", len(got))
	}
}

func TestAssemblerLostContinuation(t *testing.T) {
	t.Parallel()
	// A continued page with no packet start before it drops its first packet.
	p := rawPage(flagContinued, 0, []byte{3, 2}, []byte{1, 1, 1, 4, 4})
	pg, _, err := parsePage(p)
	if err != nil {
		t.Fatal(err)
	}
	var asm assembler
	got, err := asm.add(pg)
	if err != nil || len(got) != 1 || !bytes.Equal(got[0], []byte{4, 4}) {
		t.Fatalf("got %v, %v", got, err)
	}
	// An unfinished packet followed by a page that is not continued is dropped.
	asm = assembler{}
	a, _, _ := parsePage(rawPage(0, -1, []byte{255}, bytes.Repeat([]byte{1}, 255)))
	b, _, _ := parsePage(rawPage(0, 0, []byte{1}, []byte{6}))
	if _, err := asm.add(a); err != nil {
		t.Fatal(err)
	}
	got, err = asm.add(b)
	if err != nil || len(got) != 1 || !bytes.Equal(got[0], []byte{6}) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestAssemblerOversizedPacket(t *testing.T) {
	t.Parallel()
	var asm assembler
	full := rawPage(0, -1, bytes.Repeat([]byte{255}, 255), make([]byte, 255*255))
	var err error
	for range maxPacketLen/(255*255) + 2 {
		pg, _, perr := parsePage(full)
		if perr != nil {
			t.Fatal(perr)
		}
		if _, err = asm.add(pg); err != nil {
			break
		}
		full = rawPage(flagContinued, -1, bytes.Repeat([]byte{255}, 255), make([]byte, 255*255))
	}
	if err == nil {
		t.Fatal("oversized packet accepted")
	}
}

func TestPacketSamples48(t *testing.T) {
	t.Parallel()
	tests := []struct {
		pkt  []byte
		want int
	}{
		{nil, 0},
		{[]byte{0x00 << 3}, 480},       // SILK NB 10 ms
		{[]byte{0x03 << 3}, 2880},      // SILK 60 ms
		{[]byte{0x0D<<3 | 1, 0}, 1920}, // hybrid 20 ms, two frames
		{[]byte{0x10 << 3}, 120},       // CELT 2.5 ms
		{[]byte{0x13<<3 | 3, 3}, 2880}, // CELT 20 ms, three frames
		{[]byte{0x13<<3 | 3}, 0},       // code 3 without a frame count
	}
	for _, tt := range tests {
		if got := packetSamples48(tt.pkt); got != tt.want {
			t.Errorf("packetSamples48(%x) = %d, want %d", tt.pkt, got, tt.want)
		}
	}
}
