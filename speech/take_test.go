package speech_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"
)

func chunk(n int) speech.Chunk {
	return speech.Chunk{Audio: audio.PCM{Rate: 24000, Samples: make([]int16, n)}}
}

func TestTakeLifecycle(t *testing.T) {
	t.Parallel()
	take := speech.NewTake(24000)
	take.AppendText("Hi")
	take.Append(speech.Chunk{
		Audio: audio.PCM{Rate: 24000, Samples: []int16{1, 2, 3}},
		Align: []speech.Char{{R: 'H', End: time.Millisecond}},
	})
	buf := make([]int16, 2)
	if n := take.Read(0, buf); n != 2 || buf[0] != 1 || buf[1] != 2 {
		t.Errorf("Read(0) = %d %v", n, buf)
	}
	if n := take.Read(2, buf); n != 1 || buf[0] != 3 {
		t.Errorf("Read(2) = %d %v", n, buf)
	}
	if n := take.Read(3, buf); n != 0 {
		t.Errorf("Read past end = %d", n)
	}
	if st := take.Snapshot(); st.Done || st.Samples != 3 || st.Text != "Hi" {
		t.Errorf("snapshot = %+v", st)
	}
	ch := take.Changed()
	take.Done(nil)
	<-ch
	take.Done(errors.New("late"))
	take.Append(chunk(10))
	line, err := take.Finished(t.Context())
	if err != nil || len(line.Audio.Samples) != 3 || line.Text != "Hi" || len(line.Align) != 1 || line.Audio.Rate != 24000 {
		t.Errorf("line = %+v, err = %v", line, err)
	}
}

func TestTakeResamplesAppendedAudio(t *testing.T) {
	t.Parallel()
	take := speech.NewTake(16000)
	take.Append(speech.Chunk{Audio: audio.PCM{Rate: 8000, Samples: make([]int16, 100)}})
	if n := take.Len(); n < 199 || n > 201 {
		t.Errorf("Len = %d, want about 200", n)
	}
	if speech.NewTake(0).Rate() != 24000 {
		t.Error("default rate is not 24 kHz")
	}
}

func TestTakeStopAndFailure(t *testing.T) {
	t.Parallel()
	take := speech.NewTake(24000)
	take.Stop()
	take.Stop()
	take.Done(nil) // ignored after Stop
	if _, err := take.Finished(t.Context()); !errors.Is(err, speech.ErrStopped) {
		t.Errorf("stopped take: err = %v", err)
	}
	failed := speech.NewTake(24000)
	boom := errors.New("boom")
	failed.Done(boom)
	if _, err := failed.Finished(t.Context()); !errors.Is(err, boom) {
		t.Errorf("failed take: err = %v", err)
	}
}

func TestTakeFinishedHonoursContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if line, err := speech.NewTake(24000).Finished(ctx); line != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("Finished = %v, %v", line, err)
	}
}

func TestWhole(t *testing.T) {
	t.Parallel()
	line := &speech.Line{Text: "x", Audio: audio.PCM{Rate: 16000, Samples: []int16{5, 6}}, Align: []speech.Char{{R: 'x'}}}
	take := speech.Whole(line)
	got, err := take.Finished(t.Context())
	if err != nil || got.Text != "x" || got.Audio.Rate != 16000 || len(got.Audio.Samples) != 2 || len(got.Align) != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestFill(t *testing.T) {
	t.Parallel()
	synth := &speechtest.Synthesizer{PerChar: 10 * time.Millisecond}
	s, err := synth.SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	take := speech.NewTake(speechtest.DefaultRate)
	errc := make(chan error, 1)
	go func() { errc <- speech.Fill(t.Context(), take, s) }()
	for _, text := range []string{"Hello ", "world."} {
		take.AppendText(text)
		if err := s.Write(t.Context(), text); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	line, err := take.Finished(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if line.Text != "Hello world." || len(line.Align) != 12 {
		t.Fatalf("line = %q with %d chars", line.Text, len(line.Align))
	}
	// Alignment of the second message continues the clock of the first.
	if got := line.Align[6].Start; got != 60*time.Millisecond {
		t.Errorf("second message starts at %v, want 60ms", got)
	}
	if want := 12 * 240; len(line.Audio.Samples) != want { // 10 ms at 24 kHz is 240 samples
		t.Errorf("samples = %d, want %d", len(line.Audio.Samples), want)
	}
}

func TestFillStopAndFailure(t *testing.T) {
	t.Parallel()
	t.Run("stop", func(t *testing.T) {
		t.Parallel()
		s, _ := (&speechtest.Synthesizer{}).SynthesizeStream(t.Context())
		defer func() { _ = s.Close() }()
		take := speech.NewTake(0)
		errc := make(chan error, 1)
		go func() { errc <- speech.Fill(t.Context(), take, s) }()
		take.Stop()
		if err := <-errc; err != nil {
			t.Errorf("Fill after Stop = %v", err)
		}
		if _, err := take.Finished(t.Context()); !errors.Is(err, speech.ErrStopped) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("stream error", func(t *testing.T) {
		t.Parallel()
		s, _ := (&speechtest.Synthesizer{Err: speech.ErrRateLimited}).SynthesizeStream(t.Context())
		defer func() { _ = s.Close() }()
		take := speech.NewTake(0)
		errc := make(chan error, 1)
		go func() { errc <- speech.Fill(t.Context(), take, s) }()
		if err := s.Write(t.Context(), "x"); !errors.Is(err, speech.ErrRateLimited) {
			t.Fatalf("Write = %v", err)
		}
		if err := <-errc; !errors.Is(err, speech.ErrRateLimited) {
			t.Errorf("Fill = %v", err)
		}
		if _, err := take.Finished(t.Context()); !errors.Is(err, speech.ErrRateLimited) {
			t.Errorf("Finished = %v", err)
		}
	})
	t.Run("stopped before fill", func(t *testing.T) {
		t.Parallel()
		s, _ := (&speechtest.Synthesizer{}).SynthesizeStream(t.Context())
		defer func() { _ = s.Close() }()
		take := speech.NewTake(0)
		take.Stop()
		if err := speech.Fill(t.Context(), take, s); err != nil {
			t.Errorf("Fill = %v", err)
		}
	})
}

// TestTakeManyReaders runs under -race: readers at their own pace see every
// sample appended, in order.
func TestTakeManyReaders(t *testing.T) {
	t.Parallel()
	const total, readers = 5000, 8
	take := speech.NewTake(24000)
	var wg sync.WaitGroup
	results := make([][]int16, readers)
	for i := range readers {
		wg.Go(func() {
			buf := make([]int16, 7+i)
			pos := 0
			for {
				ch := take.Changed()
				n := take.Read(pos, buf)
				results[i] = append(results[i], buf[:n]...)
				pos += n
				if n > 0 {
					continue
				}
				if take.Snapshot().Done {
					if take.Read(pos, buf) == 0 {
						return
					}
					continue
				}
				<-ch
			}
		})
	}
	for i := range total / 100 {
		c := chunk(100)
		for j := range c.Audio.Samples {
			c.Audio.Samples[j] = int16(i*100 + j)
		}
		take.Append(c)
	}
	take.Done(nil)
	wg.Wait()
	want := make([]int16, total)
	for i := range want {
		want[i] = int16(i)
	}
	for i, got := range results {
		if !slices.Equal(got, want) {
			t.Errorf("reader %d saw %d samples, differing from the take", i, len(got))
		}
	}
}
