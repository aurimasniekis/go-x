package speechtest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
)

// timeout bounds every wait in the suites; a healthy provider is far faster.
const timeout = 10 * time.Second

// Run checks the [speech.RecognitionStream] contract of the recognizers
// newRecognizer returns: a name, an idempotent Close, [speech.ErrClosed]
// from Write and CloseSend after Close, and an Events sequence that ends
// after CloseSend, after Close and on context cancellation. newRecognizer is
// called once per check; it should return a provider wired to a fake server and register
// its cleanup with t.Cleanup. The checks write a little silence.
func Run(t *testing.T, newRecognizer func(t *testing.T) speech.Recognizer) {
	t.Helper()
	silence := audio.PCM{Rate: 16000, Samples: make([]int16, 1600)}

	open := func(t *testing.T, ctx context.Context) speech.RecognitionStream {
		t.Helper()
		s, err := newRecognizer(t).Recognize(ctx)
		if err != nil {
			t.Fatalf("Recognize: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	drain := func(t *testing.T, ctx context.Context, s speech.RecognitionStream) <-chan struct{} {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			for ev, err := range s.Events(ctx) {
				_, _ = ev, err // draining
			}
		}()
		return done
	}
	waitDone := func(t *testing.T, done <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(timeout):
			t.Fatalf("%s: Events did not end within %v", what, timeout)
		}
	}

	t.Run("name", func(t *testing.T) {
		t.Parallel()
		if newRecognizer(t).Name() == "" {
			t.Error("Name is empty")
		}
	})
	t.Run("close is idempotent", func(t *testing.T) {
		t.Parallel()
		s := open(t, t.Context())
		if err := s.Close(); err != nil {
			t.Fatalf("first Close: %v", err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
	})
	t.Run("write after close", func(t *testing.T) {
		t.Parallel()
		s := open(t, t.Context())
		_ = s.Close()
		if err := s.Write(t.Context(), silence); !errors.Is(err, speech.ErrClosed) {
			t.Errorf("Write after Close = %v, want ErrClosed", err)
		}
		if err := s.CloseSend(t.Context()); !errors.Is(err, speech.ErrClosed) {
			t.Errorf("CloseSend after Close = %v, want ErrClosed", err)
		}
	})
	t.Run("close ends events", func(t *testing.T) {
		t.Parallel()
		s := open(t, t.Context())
		done := drain(t, t.Context(), s)
		if err := s.Write(t.Context(), silence); err != nil {
			t.Fatalf("Write: %v", err)
		}
		_ = s.Close()
		waitDone(t, done, "after Close")
	})
	t.Run("close send ends events", func(t *testing.T) {
		t.Parallel()
		s := open(t, t.Context())
		done := drain(t, t.Context(), s)
		if err := s.Write(t.Context(), silence); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := s.CloseSend(t.Context()); err != nil {
			t.Fatalf("CloseSend: %v", err)
		}
		waitDone(t, done, "after CloseSend")
	})
	t.Run("context ends events", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := open(t, t.Context())
		done := drain(t, ctx, s)
		cancel()
		waitDone(t, done, "after cancel")
	})
}

// RunSynthesizer checks the [speech.SynthesisStream] contract of the
// synthesizers newSynth returns, like [Run] does for recognizers: an
// idempotent Close, [speech.ErrClosed] after Close, and a Chunks sequence
// that ends after CloseSend, after Close and on context cancellation.
func RunSynthesizer(t *testing.T, newSynth func(t *testing.T) speech.StreamSynthesizer) {
	t.Helper()
	open := func(t *testing.T) speech.SynthesisStream {
		t.Helper()
		s, err := newSynth(t).SynthesizeStream(t.Context())
		if err != nil {
			t.Fatalf("SynthesizeStream: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	drain := func(ctx context.Context, s speech.SynthesisStream) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for c, err := range s.Chunks(ctx) {
				_, _ = c, err // draining
			}
		}()
		return done
	}
	waitDone := func(t *testing.T, done <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(timeout):
			t.Fatalf("%s: Chunks did not end within %v", what, timeout)
		}
	}

	t.Run("close is idempotent", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		if err := s.Close(); err != nil {
			t.Fatalf("first Close: %v", err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
	})
	t.Run("write after close", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		_ = s.Close()
		if err := s.Write(t.Context(), "hello"); !errors.Is(err, speech.ErrClosed) {
			t.Errorf("Write after Close = %v, want ErrClosed", err)
		}
	})
	t.Run("close send ends chunks", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		done := drain(t.Context(), s)
		if err := s.Write(t.Context(), "Hello there."); err != nil {
			t.Fatalf("Write: %v", err)
		}
		if err := s.CloseSend(t.Context()); err != nil {
			t.Fatalf("CloseSend: %v", err)
		}
		waitDone(t, done, "after CloseSend")
	})
	t.Run("close ends chunks", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		done := drain(t.Context(), s)
		_ = s.Close()
		waitDone(t, done, "after Close")
	})
	t.Run("context ends chunks", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := open(t)
		done := drain(ctx, s)
		cancel()
		waitDone(t, done, "after cancel")
	})
}
