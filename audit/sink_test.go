package audit_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/audit/audittest"
)

func TestMemorySinkConformance(t *testing.T) {
	t.Parallel()
	audittest.Run(t, func(*testing.T) audittest.Harness {
		sink := &audit.MemorySink{}
		return audittest.Harness{
			Sink:   sink,
			Events: func(context.Context) ([]audit.Event, error) { return sink.Events(), nil },
		}
	})
}

func TestTeeConformance(t *testing.T) {
	t.Parallel()
	audittest.Run(t, func(*testing.T) audittest.Harness {
		first, second := &audit.MemorySink{}, &audit.MemorySink{}
		return audittest.Harness{
			Sink: audit.Tee(first, nil, second),
			Events: func(context.Context) ([]audit.Event, error) {
				if first.Len() != second.Len() {
					return nil, errors.New("sinks differ")
				}
				return second.Events(), nil
			},
		}
	})
}

func TestMemorySink(t *testing.T) {
	t.Parallel()
	var m audit.MemorySink
	if err := m.Write(t.Context(), audit.Event{Action: "a.b", Details: map[string]any{"k": 1}}); err != nil {
		t.Fatal(err)
	}
	evs := m.Events()
	evs[0].Details["k"] = 2
	if got := m.Events()[0].Details["k"]; got != 1 {
		t.Errorf("stored details changed through Events: %v", got)
	}
	if m.Len() != 1 {
		t.Errorf("Len = %d", m.Len())
	}
	m.Reset()
	if m.Len() != 0 || len(m.Events()) != 0 {
		t.Errorf("Reset kept events")
	}
}

func TestTee(t *testing.T) {
	t.Parallel()
	errA, errB := errors.New("a failed"), errors.New("b failed")
	ok := &audit.MemorySink{}
	fail := func(err error) audit.Sink {
		return audit.SinkFunc(func(context.Context, audit.Event) error { return err })
	}
	err := audit.Tee(fail(errA), ok, fail(errB)).Write(t.Context(), audit.Event{Action: "a.b"})
	if !errors.Is(err, errA) || !errors.Is(err, errB) {
		t.Errorf("Tee error = %v, want both", err)
	}
	if ok.Len() != 1 {
		t.Errorf("the healthy sink got %d events, want 1", ok.Len())
	}
	if err := audit.Tee().Write(t.Context(), audit.Event{}); err != nil {
		t.Errorf("empty Tee = %v", err)
	}
}
