package audittest_test

import (
	"context"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/audit/audittest"
)

func TestRunMemorySink(t *testing.T) {
	t.Parallel()
	audittest.Run(t, func(*testing.T) audittest.Harness {
		sink := &audit.MemorySink{}
		return audittest.Harness{
			Sink:   sink,
			Events: func(context.Context) ([]audit.Event, error) { return sink.Events(), nil },
		}
	})
}

// sqlLike writes through the querier and never stores in memory.
type sqlLike struct{ audit.MemorySink }

func (s *sqlLike) WriteTx(ctx context.Context, q audit.Querier, _ audit.Event) error {
	_, err := q.ExecContext(ctx, "INSERT")
	return err
}

func TestRunSQLLikeSink(t *testing.T) {
	t.Parallel()
	audittest.Run(t, func(*testing.T) audittest.Harness {
		s := &sqlLike{}
		return audittest.Harness{Sink: s, Events: func(context.Context) ([]audit.Event, error) { return s.Events(), nil }}
	})
}

// millis stores times with millisecond precision and returns events newest
// first, like a store ordered by time descending.
type millis struct{ audit.MemorySink }

func (m *millis) events(context.Context) ([]audit.Event, error) {
	evs := m.Events()
	for i := range evs {
		evs[i].Time = evs[i].Time.Truncate(1e6)
	}
	for i, j := 0, len(evs)-1; i < j; i, j = i+1, j-1 {
		evs[i], evs[j] = evs[j], evs[i]
	}
	return evs, nil
}

func TestRunPrecisionAndUnordered(t *testing.T) {
	t.Parallel()
	audittest.Run(t, func(*testing.T) audittest.Harness {
		m := &millis{}
		return audittest.Harness{Sink: m, Events: m.events, TimePrecision: 1e6, Unordered: true}
	})
}

func TestFull(t *testing.T) {
	t.Parallel()
	a, b := audittest.Full(), audittest.Full()
	a.Details["field"] = "changed"
	if b.Details["field"] != "name" {
		t.Error("Full shares its details map between calls")
	}
	if err := audit.New(nil).Record(t.Context(), a); err != nil {
		t.Errorf("Full is not a valid event: %v", err)
	}
}
