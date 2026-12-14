package speech_test

import (
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
)

func tone(rate, n int) audio.PCM {
	p := audio.PCM{Rate: rate, Samples: make([]int16, n)}
	for i := range p.Samples {
		p.Samples[i] = 1000
	}
	return p
}

func completeTake(rate, n int) *speech.Take {
	t := speech.NewTake(rate)
	t.Append(speech.Chunk{Audio: tone(rate, n)})
	t.Done(nil)
	return t
}

func countTone(f []int16) int {
	n := 0
	for _, s := range f {
		if s != 0 {
			n++
		}
	}
	return n
}

func TestPacerPlaysFramesAndPads(t *testing.T) {
	t.Parallel()
	p := speech.NewPacer(24000, 10*time.Millisecond)
	if p.FrameSamples() != 240 {
		t.Fatalf("FrameSamples = %d", p.FrameSamples())
	}
	p.Push("a", completeTake(24000, 500))
	p.Push("b", completeTake(24000, 240))

	f, ended := p.Next()
	if len(f) != 240 || countTone(f) != 240 || len(ended) != 0 {
		t.Fatalf("frame 1: %d samples, %d tone, ended %v", len(f), countTone(f), ended)
	}
	f, _ = p.Next()
	if countTone(f) != 240 {
		t.Fatalf("frame 2 has %d tone samples", countTone(f))
	}
	f, ended = p.Next() // 20 samples left of a, padded with silence
	if countTone(f) != 20 || len(ended) != 0 {
		t.Fatalf("frame 3: %d tone, ended %v", countTone(f), ended)
	}
	f, ended = p.Next() // a ends, b plays
	if countTone(f) != 240 || len(ended) != 1 || ended[0].ID != "a" || ended[0].Err != nil {
		t.Fatalf("frame 4: %d tone, ended %v", countTone(f), ended)
	}
	f, ended = p.Next()
	if countTone(f) != 0 || len(ended) != 1 || ended[0].ID != "b" {
		t.Fatalf("frame 5: %d tone, ended %v", countTone(f), ended)
	}
	if f, ended = p.Next(); countTone(f) != 0 || len(ended) != 0 || p.Pending() != 0 || p.Gaps() != 0 {
		t.Errorf("idle: %d tone, ended %v, pending %d, gaps %d", countTone(f), ended, p.Pending(), p.Gaps())
	}
}

func TestPacerResamplesToSink(t *testing.T) {
	t.Parallel()
	p := speech.NewPacer(48000, 10*time.Millisecond)
	if p.FrameSamples() != 480 {
		t.Fatalf("FrameSamples = %d", p.FrameSamples())
	}
	p.Push("a", completeTake(24000, 2400)) // 100 ms
	frames := 0
	for {
		f, ended := p.Next()
		if len(f) != 480 {
			t.Fatalf("frame has %d samples", len(f))
		}
		if len(ended) > 0 {
			break
		}
		frames++
		if frames > 20 {
			t.Fatal("take never ended")
		}
	}
	if frames < 10 || frames > 11 {
		t.Errorf("100 ms played as %d frames of 10 ms", frames)
	}
}

func TestPacerGapsAndPrebuffer(t *testing.T) {
	t.Parallel()
	p := speech.NewPacer(24000, 10*time.Millisecond, speech.WithPrebuffer(20*time.Millisecond))
	take := speech.NewTake(24000)
	p.Push("a", take)

	take.Append(speech.Chunk{Audio: tone(24000, 100)}) // below the 480-sample prebuffer
	if f, _ := p.Next(); countTone(f) != 0 || p.Gaps() != 0 {
		t.Fatalf("played before the prebuffer filled (gaps %d)", p.Gaps())
	}
	take.Append(speech.Chunk{Audio: tone(24000, 400)}) // 500 samples, enough
	f, _ := p.Next()
	if countTone(f) != 240 {
		t.Fatalf("first frame after prebuffer has %d tone samples", countTone(f))
	}
	f, _ = p.Next() // 260 samples left, one more frame, 20 remain in the chunker
	if countTone(f) != 240 || p.Gaps() != 0 {
		t.Fatalf("second frame: %d tone, gaps %d", countTone(f), p.Gaps())
	}
	f, _ = p.Next() // dry: 20 samples cannot make a frame
	if countTone(f) != 0 || p.Gaps() != 1 {
		t.Fatalf("dry frame: %d tone, gaps %d", countTone(f), p.Gaps())
	}
	take.Append(speech.Chunk{Audio: tone(24000, 220)})
	take.Done(nil)
	f, _ = p.Next()
	if countTone(f) != 240 {
		t.Fatalf("after refill: %d tone samples", countTone(f))
	}
	if _, ended := p.Next(); len(ended) != 1 {
		t.Errorf("ended = %v", ended)
	}
}

func TestPacerShortCompleteTakeStartsAtOnce(t *testing.T) {
	t.Parallel()
	p := speech.NewPacer(24000, 10*time.Millisecond) // default 200 ms prebuffer
	p.Push("a", completeTake(24000, 100))
	if f, _ := p.Next(); countTone(f) != 100 {
		t.Errorf("tone samples = %d", countTone(f))
	}
}

func TestPacerStopAndFailedTake(t *testing.T) {
	t.Parallel()
	p := speech.NewPacer(24000, 10*time.Millisecond)
	a, b := speech.NewTake(24000), completeTake(24000, 1000)
	p.Push("a", a)
	p.Push("b", b)
	ids := p.Stop()
	if len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
		t.Errorf("Stop = %v", ids)
	}
	if _, err := a.Finished(t.Context()); !errors.Is(err, speech.ErrStopped) {
		t.Errorf("stopped take: %v", err)
	}
	if f, ended := p.Next(); countTone(f) != 0 || len(ended) != 0 || p.Pending() != 0 {
		t.Error("audio after Stop")
	}

	boom := errors.New("boom")
	failed := speech.NewTake(24000)
	failed.Done(boom)
	p.Push("f", failed)
	if _, ended := p.Next(); len(ended) != 1 || !errors.Is(ended[0].Err, boom) {
		t.Errorf("ended = %v", ended)
	}
}

func TestPacerDefaults(t *testing.T) {
	t.Parallel()
	if n := speech.NewPacer(0, 0, speech.WithPrebuffer(-time.Second)).FrameSamples(); n != 480 {
		t.Errorf("default frame = %d samples, want 480", n)
	}
}

func TestPacerFrameSizeNotDivisibleByNanoseconds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rate  int
		frame time.Duration
		want  int
	}{
		{22050, 10 * time.Millisecond, 220},
		{44100, 15 * time.Millisecond, 661},
		{48000, 10 * time.Millisecond, 480},
	} {
		p := speech.NewPacer(tc.rate, tc.frame)
		if p.FrameSamples() != tc.want {
			t.Fatalf("%d Hz: FrameSamples = %d, want %d", tc.rate, p.FrameSamples(), tc.want)
		}
		p.Push("a", completeTake(tc.rate, tc.want*5))
		for i := range 5 {
			f, _ := p.Next()
			if countTone(f) != tc.want {
				t.Fatalf("%d Hz frame %d: %d tone samples, want all %d", tc.rate, i, countTone(f), tc.want)
			}
		}
	}
}

func TestPacerStoppedTakeCutsAtOnce(t *testing.T) {
	t.Parallel()
	p := speech.NewPacer(24000, 10*time.Millisecond)
	live := speech.NewTake(24000)
	live.Append(speech.Chunk{Audio: tone(24000, 5000)})
	p.Push("b", live)
	if f, _ := p.Next(); countTone(f) != 240 {
		t.Fatal("take did not start")
	}
	live.Stop()
	f, ended := p.Next()
	if countTone(f) != 0 || len(ended) != 1 || !errors.Is(ended[0].Err, speech.ErrStopped) {
		t.Errorf("after Stop: %d tone, ended %v", countTone(f), ended)
	}
}
