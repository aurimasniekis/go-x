package audio_test

import (
	"bytes"
	"errors"
	"io"
	"math"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
)

func tone(rate int, d time.Duration, amp float64) audio.PCM {
	n := int(int64(rate) * int64(d) / int64(time.Second))
	s := make([]int16, n)
	for i := range s {
		s[i] = int16(amp * 32767 * math.Sin(2*math.Pi*440*float64(i)/float64(rate)))
	}
	return audio.PCM{Rate: rate, Samples: s}
}

func TestBytesRoundTrip(t *testing.T) {
	t.Parallel()
	p := audio.PCM{Rate: 16000, Samples: []int16{0, 1, -1, 32767, -32768}}
	got := audio.FromBytes(16000, p.Bytes())
	if got.Rate != 16000 || !slices.Equal(got.Samples, p.Samples) {
		t.Fatalf("round trip = %+v", got)
	}
	if odd := audio.FromBytes(8000, []byte{1, 0, 9}); len(odd.Samples) != 1 {
		t.Fatalf("odd byte not dropped: %v", odd.Samples)
	}
}

func TestDurationAndLevel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		p    audio.PCM
		dur  time.Duration
		lvl  float64
	}{
		{"zero", audio.PCM{}, 0, 0},
		{"no rate", audio.PCM{Samples: make([]int16, 10)}, 0, 0},
		{"silence", audio.PCM{Rate: 1000, Samples: make([]int16, 500)}, 500 * time.Millisecond, 0},
		{"full scale square", audio.PCM{Rate: 100, Samples: []int16{-32768, -32768}}, 20 * time.Millisecond, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.p.Duration(); got != tt.dur {
				t.Errorf("Duration = %v, want %v", got, tt.dur)
			}
			if got := tt.p.Level(); math.Abs(got-tt.lvl) > 1e-9 {
				t.Errorf("Level = %v, want %v", got, tt.lvl)
			}
		})
	}
	if got := tone(16000, 100*time.Millisecond, 1).Level(); math.Abs(got-1/math.Sqrt2) > 0.01 {
		t.Errorf("sine level = %v", got)
	}
}

func TestResample(t *testing.T) {
	t.Parallel()
	ramp := audio.PCM{Rate: 100, Samples: []int16{0, 100, 200, 300}}
	tests := []struct {
		name    string
		in      audio.PCM
		rate    int
		wantLen int
		want    []int16 // prefix, when non-nil
	}{
		{"identity", ramp, 100, 4, []int16{0, 100, 200, 300}},
		{"upsample x2", ramp, 200, 8, []int16{0, 50, 100, 150, 200, 250, 300, 300}},
		{"downsample x2", ramp, 50, 2, []int16{0, 200}},
		{"24k to 16k", tone(24000, 100*time.Millisecond, 0.5), 16000, 1600, nil},
		{"16k to 48k", tone(16000, 100*time.Millisecond, 0.5), 48000, 4800, nil},
		{"one sample", audio.PCM{Rate: 100, Samples: []int16{7}}, 1000, 10, nil},
		{"empty", audio.PCM{Rate: 100}, 200, 0, nil},
		{"tiny stays non-empty", audio.PCM{Rate: 48000, Samples: []int16{5}}, 100, 1, []int16{5}},
		{"bad target", ramp, 0, 0, nil},
		{"bad source", audio.PCM{Samples: []int16{1}}, 100, 0, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := tt.in.Resample(tt.rate)
			if len(got.Samples) != tt.wantLen {
				t.Fatalf("len = %d, want %d", len(got.Samples), tt.wantLen)
			}
			if tt.wantLen > 0 && got.Rate != tt.rate {
				t.Errorf("rate = %d", got.Rate)
			}
			if tt.want != nil && !slices.Equal(got.Samples[:len(tt.want)], tt.want) {
				t.Errorf("samples = %v, want prefix %v", got.Samples, tt.want)
			}
		})
	}
}

func TestResamplePreservesTone(t *testing.T) {
	t.Parallel()
	in := tone(24000, 200*time.Millisecond, 0.5)
	out := in.Resample(16000)
	if d := math.Abs(out.Level() - in.Level()); d > 0.01 {
		t.Errorf("level changed by %v", d)
	}
	if d := out.Duration() - in.Duration(); d < -time.Millisecond || d > time.Millisecond {
		t.Errorf("duration changed by %v", d)
	}
	if !slices.Equal(in.Resample(24000).Samples, in.Samples) {
		t.Error("identity changed samples")
	}
}

func TestWAVRoundTrip(t *testing.T) {
	t.Parallel()
	p := tone(16000, 50*time.Millisecond, 0.3)
	b := p.WAV()
	if len(b) != 44+2*len(p.Samples) {
		t.Fatalf("len = %d", len(b))
	}
	got, err := audio.DecodeWAV(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Rate != 16000 || !slices.Equal(got.Samples, p.Samples) {
		t.Fatal("round trip differs")
	}
	empty, err := audio.DecodeWAV(audio.PCM{Rate: 8000}.WAV())
	if err != nil || empty.Rate != 8000 || len(empty.Samples) != 0 {
		t.Fatalf("empty = %+v, %v", empty, err)
	}
}

// riff assembles a WAV file from raw chunks.
func riff(chunks ...[]byte) []byte {
	var body []byte
	for _, c := range chunks {
		body = append(body, c...)
	}
	h := append([]byte("RIFF\x00\x00\x00\x00WAVE"), body...)
	return h
}

func chunk(id string, body []byte) []byte {
	n := uint32(len(body))
	c := append([]byte(id), byte(n), byte(n>>8), byte(n>>16), byte(n>>24))
	c = append(c, body...)
	if len(body)%2 == 1 {
		c = append(c, 0)
	}
	return c
}

func fmtBody(tag uint16, channels uint16, rate uint32, bits uint16) []byte {
	b := make([]byte, 16)
	put16 := func(o int, v uint16) { b[o], b[o+1] = byte(v), byte(v>>8) }
	put32 := func(o int, v uint32) { put16(o, uint16(v)); put16(o+2, uint16(v>>16)) }
	put16(0, tag)
	put16(2, channels)
	put32(4, rate)
	put32(8, rate*uint32(channels)*uint32(bits/8))
	put16(12, channels*bits/8)
	put16(14, bits)
	return b
}

func TestDecodeWAV(t *testing.T) {
	t.Parallel()
	stereo := audio.PCM{Samples: []int16{100, 300, -100, -300, 7, 8}}.Bytes()
	ext := append(fmtBody(0xFFFE, 1, 8000, 16), 22, 0, 16, 0, 0, 0, 0, 0, 1, 0)
	ext = append(ext, make([]byte, 14)...)
	tests := []struct {
		name    string
		in      []byte
		want    []int16
		rate    int
		wantErr error
	}{
		{"stereo downmix", riff(chunk("fmt ", fmtBody(1, 2, 8000, 16)), chunk("data", stereo)), []int16{200, -200, 7}, 8000, nil},
		{"skips unknown chunk with padding", riff(chunk("LIST", []byte{1, 2, 3}), chunk("fmt ", fmtBody(1, 1, 8000, 16)), chunk("data", []byte{5, 0, 6, 0})), []int16{5, 6}, 8000, nil},
		{"extensible", riff(chunk("fmt ", ext), chunk("data", []byte{5, 0})), []int16{5}, 8000, nil},
		{"data size beyond input", append(riff(chunk("fmt ", fmtBody(1, 1, 8000, 16)), []byte("data\xff\xff\xff\xff")), 9, 0, 1), []int16{9}, 8000, nil},
		{"partial trailing frame", riff(chunk("fmt ", fmtBody(1, 2, 8000, 16)), chunk("data", []byte{1, 0, 1, 0, 1})), []int16{1}, 8000, nil},
		{"empty", nil, nil, 0, audio.ErrNotWAV},
		{"not riff", []byte("RIFX\x00\x00\x00\x00WAVEfmt "), nil, 0, audio.ErrNotWAV},
		{"no fmt", riff(chunk("data", []byte{1, 0})), nil, 0, audio.ErrNotWAV},
		{"no data", riff(chunk("fmt ", fmtBody(1, 1, 8000, 16))), nil, 0, audio.ErrNotWAV},
		{"short fmt", riff(chunk("fmt ", make([]byte, 8))), nil, 0, audio.ErrNotWAV},
		{"float", riff(chunk("fmt ", fmtBody(3, 1, 8000, 32)), chunk("data", nil)), nil, 0, audio.ErrUnsupportedFormat},
		{"8 bit", riff(chunk("fmt ", fmtBody(1, 1, 8000, 8)), chunk("data", nil)), nil, 0, audio.ErrUnsupportedFormat},
		{"rate too low", riff(chunk("fmt ", fmtBody(1, 1, 1, 16)), chunk("data", nil)), nil, 0, audio.ErrUnsupportedFormat},
		{"rate too high", riff(chunk("fmt ", fmtBody(1, 1, 4000000000, 16)), chunk("data", nil)), nil, 0, audio.ErrUnsupportedFormat},
		{"zero rate", riff(chunk("fmt ", fmtBody(1, 1, 0, 16)), chunk("data", nil)), nil, 0, audio.ErrUnsupportedFormat},
		{"zero channels", riff(chunk("fmt ", fmtBody(1, 0, 8000, 16)), chunk("data", nil)), nil, 0, audio.ErrUnsupportedFormat},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := audio.DecodeWAV(tt.in)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if err == nil && (got.Rate != tt.rate || !slices.Equal(got.Samples, tt.want)) {
				t.Fatalf("got %+v, want rate %d samples %v", got, tt.rate, tt.want)
			}
		})
	}
}

// memFile is an in-memory io.WriteSeeker.
type memFile struct {
	b   []byte
	pos int
	err error
}

func (m *memFile) Write(p []byte) (int, error) {
	if m.err != nil {
		return 0, m.err
	}
	if end := m.pos + len(p); end > len(m.b) {
		m.b = append(m.b, make([]byte, end-len(m.b))...)
	}
	copy(m.b[m.pos:], p)
	m.pos += len(p)
	return len(p), nil
}

func (m *memFile) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		m.pos = int(off)
	case io.SeekCurrent:
		m.pos += int(off)
	case io.SeekEnd:
		m.pos = len(m.b) + int(off)
	}
	return int64(m.pos), nil
}

func TestWAVWriter(t *testing.T) {
	t.Parallel()
	f := &memFile{}
	w := audio.NewWAVWriter(f, 16000)
	if len(f.b) != 0 {
		t.Fatal("constructor wrote")
	}
	a, b := tone(16000, 10*time.Millisecond, 0.3), tone(16000, 20*time.Millisecond, 0.2)
	if err := w.Write(a.Samples); err != nil {
		t.Fatal(err)
	}
	// Mid-stream flush: valid WAV now, and writing continues in place.
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	mid, err := audio.DecodeWAV(f.b)
	if err != nil || !slices.Equal(mid.Samples, a.Samples) {
		t.Fatalf("mid-stream decode: %v", err)
	}
	if err := w.Write(b.Samples); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	if err := w.Write(a.Samples); !errors.Is(err, audio.ErrWriterClosed) {
		t.Fatalf("write after close = %v", err)
	}
	want := slices.Concat(a.Samples, b.Samples)
	if !bytes.Equal(f.b, audio.PCM{Rate: 16000, Samples: want}.WAV()) {
		t.Fatal("file differs from PCM.WAV of the same audio")
	}
}

func TestWAVWriterEmptyAndErrors(t *testing.T) {
	t.Parallel()
	f := &memFile{}
	if err := audio.NewWAVWriter(f, 8000).Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := audio.DecodeWAV(f.b); err != nil || got.Rate != 8000 || len(got.Samples) != 0 {
		t.Fatalf("empty file = %+v, %v", got, err)
	}
	boom := errors.New("disk full")
	w := audio.NewWAVWriter(&memFile{err: boom}, 8000)
	if err := w.Write([]int16{1}); !errors.Is(err, boom) {
		t.Fatalf("write = %v", err)
	}
	if err := w.Close(); !errors.Is(err, boom) {
		t.Fatalf("sticky error lost: %v", err)
	}
}

func TestChunker(t *testing.T) {
	t.Parallel()
	c := audio.NewChunker(1000, 100*time.Millisecond)
	if c.Rate() != 1000 || c.FrameSamples() != 100 {
		t.Fatalf("rate %d frame %d", c.Rate(), c.FrameSamples())
	}
	push := func(n int) int {
		return len(c.Push(audio.PCM{Rate: 1000, Samples: make([]int16, n)}))
	}
	got := []int{push(30), push(70), push(250), push(0)}
	if want := []int{0, 1, 2, 0}; !slices.Equal(got, want) {
		t.Fatalf("frames per push = %v, want %v", got, want)
	}
	if rest := c.Rest(); len(rest) != 50 {
		t.Fatalf("rest = %d", len(rest))
	}
	if len(c.Rest()) != 0 {
		t.Fatal("Rest did not empty the chunker")
	}
}

func TestChunkerResamplesAndDefaults(t *testing.T) {
	t.Parallel()
	c := audio.NewChunker(0, 0)
	if c.Rate() != audio.DefaultChunkRate || c.FrameSamples() != 1600 {
		t.Fatalf("defaults: %d %d", c.Rate(), c.FrameSamples())
	}
	frames := c.Push(tone(24000, 250*time.Millisecond, 0.5))
	if len(frames) != 2 || len(frames[0]) != 1600 {
		t.Fatalf("frames = %d", len(frames))
	}
	if c.Push(audio.PCM{Samples: []int16{1}}) != nil {
		t.Fatal("audio without rate was not dropped")
	}
	if got := audio.NewChunker(1000, time.Nanosecond).FrameSamples(); got != 1 {
		t.Fatalf("tiny frame = %d", got)
	}
	// Frames are owned by the caller.
	a := audio.NewChunker(10, time.Second)
	f := a.Push(audio.PCM{Rate: 10, Samples: slices.Repeat([]int16{1}, 20)})
	f[0][0] = 99
	if f[1][0] != 1 {
		t.Fatal("frames share memory")
	}
}

func TestChunkerPushSizes(t *testing.T) {
	t.Parallel()
	src := tone(44100, 10*time.Second, 0.5)
	for _, size := range []int{1, 7, 100, 441, 2048} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			t.Parallel()
			c := audio.NewChunker(16000, 100*time.Millisecond)
			total := 0
			for i := 0; i < len(src.Samples); i += size {
				end := min(i+size, len(src.Samples))
				for _, f := range c.Push(audio.PCM{Rate: 44100, Samples: src.Samples[i:end]}) {
					total += len(f)
				}
			}
			total += len(c.Rest())
			if want := 160000; total < want-2 || total > want+1 {
				t.Fatalf("output = %d samples, want about %d", total, want)
			}
		})
	}
}

func TestChunkerMatchesResample(t *testing.T) {
	t.Parallel()
	src := tone(24000, 300*time.Millisecond, 0.5)
	whole := src.Resample(16000).Samples
	c := audio.NewChunker(16000, time.Second)
	for i := 0; i < len(src.Samples); i += 13 {
		c.Push(audio.PCM{Rate: 24000, Samples: src.Samples[i:min(i+13, len(src.Samples))]})
	}
	got := c.Rest()
	if len(got) < len(whole)-2 || !slices.Equal(got[:len(got)-1], whole[:len(got)-1]) {
		t.Fatalf("chunked output differs from one-shot resample (%d vs %d samples)", len(got), len(whole))
	}
}

func TestMeter(t *testing.T) {
	t.Parallel()
	var m audio.Meter
	if m.Take() != 0 {
		t.Fatal("zero Meter not empty")
	}
	m.Add(tone(16000, 500*time.Millisecond, 0.1))
	m.Add(audio.PCM{Rate: 1000, Samples: make([]int16, 250)})
	if got := m.Take(); got != 750*time.Millisecond {
		t.Fatalf("Take = %v", got)
	}
	if m.Take() != 0 {
		t.Fatal("Take did not reset")
	}
}

func TestMeterRace(t *testing.T) {
	t.Parallel()
	var m audio.Meter
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				m.Add(audio.PCM{Rate: 1000, Samples: make([]int16, 10)})
			}
		})
	}
	wg.Wait()
	if got := m.Take(); got != 8*100*10*time.Millisecond {
		t.Fatalf("Take = %v", got)
	}
}
