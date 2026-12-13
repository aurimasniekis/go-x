package sse_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/sse"
)

func TestGuardSignal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		err    error
		reason string
	}{
		{"unauthenticated", sse.ErrUnauthenticated, "unauthenticated"},
		{"forbidden wrapped", fmt.Errorf("grant removed: %w", sse.ErrForbidden), "forbidden"},
		{"other", errors.New("db down"), "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			w, _ := sse.NewWriter(rec)
			signal := make(chan struct{}, 1)
			g := sse.Guard{Check: func(context.Context) error { return tt.err }, Signal: signal}
			signal <- struct{}{}
			err := g.Run(t.Context(), w)
			if !errors.Is(err, tt.err) {
				t.Fatalf("Run = %v, want %v", err, tt.err)
			}
			want := "event: end\ndata: {\"reason\":\"" + tt.reason + "\"}\n\n"
			if got := rec.Body.String(); got != want {
				t.Errorf("body = %q, want %q", got, want)
			}
		})
	}
}

func TestGuardTick(t *testing.T) {
	t.Parallel()
	fake := clock.NewFake(time.Unix(0, 0))
	rec := httptest.NewRecorder()
	w, _ := sse.NewWriter(rec, sse.WithClock(fake))
	checks := 0
	g := sse.Guard{
		Every: 30 * time.Second,
		Check: func(context.Context) error {
			checks++
			if checks == 3 {
				return sse.ErrUnauthenticated
			}
			return nil
		},
	}
	done := make(chan error, 1)
	go func() { done <- g.Run(t.Context(), w) }()
	for range 3 {
		if err := fake.AwaitWaiters(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		fake.Advance(30 * time.Second)
	}
	if err := <-done; !errors.Is(err, sse.ErrUnauthenticated) {
		t.Fatalf("Run = %v", err)
	}
	if checks != 3 {
		t.Errorf("checks = %d, want 3", checks)
	}
	if got, want := rec.Body.String(), "event: end\ndata: {\"reason\":\"unauthenticated\"}\n\n"; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestGuardContinuesAndStops(t *testing.T) {
	t.Parallel()
	t.Run("signal ok then ctx done", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		w, _ := sse.NewWriter(rec)
		signal := make(chan struct{})
		checked := make(chan struct{})
		g := sse.Guard{Signal: signal, Check: func(context.Context) error { checked <- struct{}{}; return nil }}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- g.Run(ctx, w) }()
		signal <- struct{}{}
		<-checked
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
		if rec.Body.Len() != 0 {
			t.Errorf("wrote %q", rec.Body.String())
		}
	})
	t.Run("closed signal ignored", func(t *testing.T) {
		t.Parallel()
		w, _ := sse.NewWriter(httptest.NewRecorder())
		signal := make(chan struct{})
		close(signal)
		g := sse.Guard{Signal: signal, Check: func(context.Context) error { return nil }}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- g.Run(ctx, w) }()
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run = %v", err)
		}
	})
	t.Run("zero guard waits for ctx", func(t *testing.T) {
		t.Parallel()
		w, _ := sse.NewWriter(httptest.NewRecorder())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := (sse.Guard{}).Run(ctx, w); err != nil {
			t.Fatalf("Run = %v", err)
		}
	})
	t.Run("final write failure is joined", func(t *testing.T) {
		t.Parallel()
		w, _ := sse.NewWriter(failWriter{httptest.NewRecorder()})
		signal := make(chan struct{}, 1)
		signal <- struct{}{}
		g := sse.Guard{Signal: signal, Check: func(context.Context) error { return sse.ErrForbidden }}
		err := g.Run(t.Context(), w)
		if !errors.Is(err, sse.ErrForbidden) || err.Error() == sse.ErrForbidden.Error() {
			t.Fatalf("Run = %v", err)
		}
	})
}
