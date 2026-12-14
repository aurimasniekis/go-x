package oggopus

import (
	"errors"
	"math"
	"runtime"
	"testing"
	"time"
)

// buildOgg returns a valid Ogg Opus file whose audio pages carry pkts (up to
// 255 per page); the last page has granule lastGranule.
func buildOgg(pkts [][]byte, lastGranule int64) []byte {
	var out []byte
	seq := uint32(0)
	out = appendPage(out, flagBOS, 0, 7, seq, [][]byte{appendHead(nil, 312, 48000)})
	seq++
	out = appendPage(out, 0, 0, 7, seq, [][]byte{appendTags(nil)})
	seq++
	for len(pkts) > 0 {
		k := min(255, len(pkts))
		flags, g := byte(0), int64(-1)
		if k == len(pkts) {
			flags, g = flagEOS, lastGranule
		}
		out = appendPage(out, flags, g, 7, seq, pkts[:k])
		seq++
		pkts = pkts[k:]
	}
	return out
}

// allocated returns the bytes f allocates in total.
func allocated(f func()) uint64 {
	runtime.GC()
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

func repeat(p []byte, n int) [][]byte {
	pkts := make([][]byte, n)
	for i := range pkts {
		pkts[i] = p
	}
	return pkts
}

// Zero-length packets must not cost memory per packet: a ~2 MB file of 2M
// empty packets once allocated hundreds of MiB.
//
//nolint:paralleltest // measures global allocation counters
func TestZeroLengthPacketsBounded(t *testing.T) {
	f := buildOgg(repeat([]byte{}, 255*8000), 0)
	var derr, perr error
	a := allocated(func() { _, derr = Decode(f, WithMaxDuration(time.Second)) })
	if derr != nil {
		t.Errorf("Decode: %v", derr)
	}
	if a > 4*uint64(len(f)) {
		t.Errorf("Decode allocated %d bytes for a %d-byte file", a, len(f))
	}
	var info Info
	a = allocated(func() { info, perr = Probe(f) })
	if perr != nil || info.Packets != 0 {
		t.Errorf("Probe = %+v, %v", info, perr)
	}
	if a > 4*uint64(len(f)) {
		t.Errorf("Probe allocated %d bytes for a %d-byte file", a, len(f))
	}
}

// Tiny packets that announce long audio are rejected from their headers,
// before anything proportional to the audio is allocated.
//
//nolint:paralleltest // measures global allocation counters
func TestTinyPacketsRejectedBeforeAllocation(t *testing.T) {
	cands := map[string][]byte{
		"silk60-code0":  {11 << 3},
		"silk60-code3":  {11<<3 | 3, 2},
		"celt20-code0":  {31 << 3},
		"celt2.5-code3": {28<<3 | 3, 48},
	}
	for name, p := range cands {
		per := packetSamples48(p)
		f := buildOgg(repeat(p, 60*60*48000/per), -1) // one hour
		var err error
		a := allocated(func() { _, err = Decode(f) })
		if !errors.Is(err, ErrTooLong) {
			t.Errorf("%s: err = %v, want ErrTooLong", name, err)
		}
		// An hour of audio would be 345 MB; slice headers for the packets
		// up to the limit are all that may be held.
		if a > 16<<20 {
			t.Errorf("%s: allocated %d bytes", name, a)
		}
	}
}

// A granule far below the announced audio must not cost the full decode.
//
//nolint:paralleltest // measures global allocation counters
func TestShortGranuleStopsEarly(t *testing.T) {
	p := []byte{11 << 3} // 60 ms
	f := buildOgg(repeat(p, 5000), 312+4800)
	var pcmLen int
	a := allocated(func() {
		pcm, err := Decode(f)
		if err != nil {
			t.Error(err)
		}
		pcmLen = len(pcm.Samples)
	})
	if pcmLen != 4800 {
		t.Errorf("len = %d, want 4800", pcmLen)
	}
	if a > 4<<20 {
		t.Errorf("allocated %d bytes for 4800 samples", a)
	}
}

func TestMalformedPacketRejectedOnDecode(t *testing.T) {
	t.Parallel()
	f := buildOgg(repeat([]byte{11<<3 | 3}, 10), -1) // code 3 without a frame count
	if _, err := Decode(f); !errors.Is(err, ErrInvalidOgg) {
		t.Errorf("err = %v, want ErrInvalidOgg", err)
	}
	if info, err := Probe(f); err != nil || info.Packets != 10 {
		t.Errorf("Probe = %+v, %v", info, err)
	}
}

func TestProbeForgedGranule(t *testing.T) {
	t.Parallel()
	for _, g := range []int64{1 << 40, 1 << 55, math.MaxInt64} {
		f := buildOgg([][]byte{{11 << 3}}, g) // one 60 ms packet
		info, err := Probe(f)
		if err != nil {
			t.Fatal(err)
		}
		if want := 60*time.Millisecond - 312*time.Second/48000; info.Duration != want {
			t.Errorf("granule %d: Duration = %v, want %v", g, info.Duration, want)
		}
	}
}

func TestMaxDurationClamped(t *testing.T) {
	t.Parallel()
	f := buildOgg([][]byte{{11 << 3}, {11 << 3}}, -1)
	for _, d := range []time.Duration{time.Hour, 200000 * time.Hour, math.MaxInt64} {
		pcm, err := Decode(f, WithMaxDuration(d))
		if err != nil {
			t.Errorf("WithMaxDuration(%v): %v", d, err)
		} else if len(pcm.Samples) != 2*2880-312 {
			t.Errorf("WithMaxDuration(%v): %d samples", d, len(pcm.Samples))
		}
	}
	if _, err := Decode(f, WithMaxDuration(100*time.Millisecond)); !errors.Is(err, ErrTooLong) {
		t.Errorf("err = %v, want ErrTooLong", err)
	}
}

func TestTruncatedFileIsInvalid(t *testing.T) {
	t.Parallel()
	b := readFixture(t, "hybrid.opus")
	for _, cut := range []int{len(b) - 1, len(b) / 2} {
		if _, err := Decode(b[:cut]); !errors.Is(err, ErrInvalidOgg) {
			t.Errorf("Decode cut %d: %v", cut, err)
		}
		if _, err := Probe(b[:cut]); !errors.Is(err, ErrInvalidOgg) {
			t.Errorf("Probe cut %d: %v", cut, err)
		}
	}
}
