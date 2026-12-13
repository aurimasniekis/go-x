package vad_test

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio/vad"
)

const rate = 16000

func ms(n int) int { return rate * n / 1000 }

func tone(n int, amp float64) []int16 {
	s := make([]int16, n)
	for i := range s {
		s[i] = int16(amp * 32767 * math.Sin(2*math.Pi*300*float64(i)/rate))
	}
	return s
}

func noise(n int, amp float64) []int16 {
	// A tiny linear congruential generator keeps the fixture deterministic.
	state := uint32(12345)
	s := make([]int16, n)
	for i := range s {
		state = state*1664525 + 1013904223
		s[i] = int16(amp * 32767 * (2*float64(state>>8)/float64(1<<24) - 1))
	}
	return s
}

func silence(n int) []int16 { return make([]int16, n) }

func feed(d *vad.Detector, parts ...[]int16) []vad.Event {
	var ev []vad.Event
	for _, p := range parts {
		ev = append(ev, d.Push(p)...)
	}
	return ev
}

func kinds(ev []vad.Event) []vad.Kind {
	var k []vad.Kind
	for _, e := range ev {
		k = append(k, e.Kind)
	}
	return k
}

func TestFlushDoesNotSpliceAfterDroppedSilence(t *testing.T) {
	t.Parallel()
	d := vad.New(vad.Config{Silence: 5 * time.Second})
	feed(d, silence(ms(500)), tone(ms(400), 0.3), silence(ms(500)), tone(5, 0.3))
	got := d.Flush()
	// preroll 300 + speech 400 + trail 200, never the 5 later samples
	if want := ms(900); len(got) > want+ms(40) {
		t.Fatalf("flush = %d samples, want about %d (no spliced remainder)", len(got), want)
	}
}

func TestSteadyNoiseAboveLevelIsCutAtMax(t *testing.T) {
	t.Parallel()
	d := vad.New(vad.Config{Max: 2 * time.Second})
	ev := feed(d, silence(ms(1000)), noise(ms(5000), 0.1))
	var truncated int
	for _, e := range ev {
		if e.Kind == vad.End && e.Truncated {
			truncated++
		}
	}
	if truncated < 2 {
		t.Fatalf("events = %v, want truncated utterances every Max", kinds(ev))
	}
}

func TestOneUtterance(t *testing.T) {
	t.Parallel()
	d := vad.New(vad.Config{})
	ev := feed(d, silence(ms(500)), tone(ms(1000), 0.3), silence(ms(1500)))
	if want := []vad.Kind{vad.Start, vad.End}; !slices.Equal(kinds(ev), want) {
		t.Fatalf("events = %v, want %v", kinds(ev), want)
	}
	end := ev[1]
	if end.Truncated || ev[0].Samples != nil {
		t.Fatalf("unexpected flags: %+v", ev)
	}
	// preroll 300 + speech 1000 + trail 200, to within a frame or two
	want := ms(1500)
	if got := len(end.Samples); got < want-ms(40) || got > want+ms(40) {
		t.Fatalf("utterance = %d samples, want about %d", got, want)
	}
	if d.Speaking() {
		t.Fatal("still speaking")
	}
}

func TestIgnoresClicksAndNoise(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		parts [][]int16
	}{
		{"short click", [][]int16{silence(ms(300)), tone(ms(60), 0.8), silence(ms(1500))}},
		{"repeated clicks", [][]int16{tone(ms(40), 0.8), silence(ms(100)), tone(ms(40), 0.8), silence(ms(100)), tone(ms(40), 0.8), silence(ms(1000))}},
		{"background noise", [][]int16{noise(ms(3000), 0.01)}},
		{"silence", [][]int16{silence(ms(2000))}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if ev := feed(vad.New(vad.Config{}), tt.parts...); len(ev) != 0 {
				t.Fatalf("events = %v", kinds(ev))
			}
		})
	}
}

func TestNoiseFloorRaisesThreshold(t *testing.T) {
	t.Parallel()
	d := vad.New(vad.Config{})
	// Noise at 0.05 is above Level (0.02) but becomes the floor, so it
	// should stop counting as speech once tracked; louder speech still does.
	ev := feed(d, noise(ms(100), 0.001), noise(ms(4000), 0.05))
	for _, e := range ev[min(len(ev), 1):] {
		if e.Kind == vad.Start {
			t.Fatalf("steady noise kept triggering: %v", kinds(ev))
		}
	}
	ev = feed(d, silence(ms(1000)), tone(ms(600), 0.9), silence(ms(1500)))
	if !slices.Contains(kinds(ev), vad.End) {
		t.Fatalf("loud speech missed: %v", kinds(ev))
	}
}

func TestShortPausesJoined(t *testing.T) {
	t.Parallel()
	d := vad.New(vad.Config{})
	ev := feed(d, tone(ms(500), 0.3), silence(ms(400)), tone(ms(500), 0.3), silence(ms(1500)))
	if want := []vad.Kind{vad.Start, vad.End}; !slices.Equal(kinds(ev), want) {
		t.Fatalf("events = %v, want %v", kinds(ev), want)
	}
}

func TestLongPauseSplits(t *testing.T) {
	t.Parallel()
	d := vad.New(vad.Config{})
	ev := feed(d, tone(ms(500), 0.3), silence(ms(1000)), tone(ms(500), 0.3), silence(ms(1000)))
	if want := []vad.Kind{vad.Start, vad.End, vad.Start, vad.End}; !slices.Equal(kinds(ev), want) {
		t.Fatalf("events = %v, want %v", kinds(ev), want)
	}
}

func TestMaxCut(t *testing.T) {
	t.Parallel()
	d := vad.New(vad.Config{Max: 2 * time.Second})
	ev := feed(d, tone(ms(2500), 0.3))
	// Speech continues past the cut, so a new utterance starts.
	if len(ev) != 3 || ev[2].Kind != vad.Start || ev[1].Kind != vad.End || !ev[1].Truncated {
		t.Fatalf("events = %+v", kinds(ev))
	}
	if got := len(ev[1].Samples); got < ms(1960) || got > ms(2040) {
		t.Fatalf("cut at %d samples", got)
	}
}

func TestFlush(t *testing.T) {
	t.Parallel()
	d := vad.New(vad.Config{})
	if got := d.Flush(); got != nil {
		t.Fatalf("idle Flush = %d samples", len(got))
	}
	feed(d, tone(ms(100), 0.3)) // below MinSpeech: discarded
	if d.Flush() != nil {
		t.Fatal("sub-threshold audio returned")
	}
	ev := feed(d, tone(ms(500), 0.3), silence(ms(100)), tone(ms(5), 0.3))
	if want := []vad.Kind{vad.Start}; !slices.Equal(kinds(ev), want) || !d.Speaking() {
		t.Fatalf("events = %v", kinds(ev))
	}
	got := d.Flush()
	if len(got) < ms(500) || len(got) > ms(700) {
		t.Fatalf("Flush = %d samples", len(got))
	}
	if d.Speaking() || d.Flush() != nil {
		t.Fatal("not reset")
	}
}

func TestOddPushSizes(t *testing.T) {
	t.Parallel()
	all := slices.Concat(silence(ms(200)), tone(ms(800), 0.3), silence(ms(1200)))
	want := kinds(feed(vad.New(vad.Config{}), all))
	d := vad.New(vad.Config{})
	var got []vad.Event
	for i := 0; i < len(all); i += 37 {
		got = append(got, d.Push(all[i:min(i+37, len(all))])...)
	}
	if !slices.Equal(kinds(got), want) || len(want) != 2 {
		t.Fatalf("odd pushes: %v, want %v", kinds(got), want)
	}
}

func TestConfigValidation(t *testing.T) {
	t.Parallel()
	// Trail larger than Silence is clamped; 8 kHz works; tiny durations round up.
	d := vad.New(vad.Config{Rate: 8000, Silence: 100 * time.Millisecond, Trail: time.Second, MinSpeech: time.Millisecond, Preroll: time.Millisecond})
	s := tone(8000, 0.3)
	ev := feed(d, s, silence(8000))
	if want := []vad.Kind{vad.Start, vad.End}; !slices.Equal(kinds(ev), want) {
		t.Fatalf("events = %v", kinds(ev))
	}
}

func TestKindString(t *testing.T) {
	t.Parallel()
	for k, want := range map[vad.Kind]string{vad.Start: "start", vad.End: "end", 0: "unknown"} {
		if k.String() != want {
			t.Errorf("%d = %q", k, k.String())
		}
	}
}

func FuzzPush(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4}, 7)
	f.Fuzz(func(t *testing.T, b []byte, step int) {
		d := vad.New(vad.Config{Rate: 1000})
		s := make([]int16, len(b))
		for i, v := range b {
			s[i] = int16(v) * 200
		}
		step = max(step, 1)
		for i := 0; i < len(s); i += step {
			d.Push(s[i:min(i+step, len(s))])
		}
		d.Flush()
	})
}

func BenchmarkPush(b *testing.B) {
	d := vad.New(vad.Config{})
	s := tone(ms(100), 0.3)
	for b.Loop() {
		d.Push(s)
	}
}
