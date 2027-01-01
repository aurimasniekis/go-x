package auditbuffer_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditbuffer"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/clock"
)

// lostAnswer writes to a chain and loses the first answer.
type lostAnswer struct {
	chain audit.Sink

	mu      sync.Mutex
	answers []error // of the chain
}

func (s *lostAnswer) Write(ctx context.Context, e audit.Event) error {
	err := s.chain.Write(ctx, e)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers = append(s.answers, err)
	if len(s.answers) == 1 {
		return errDown
	}
	return err
}

func (s *lostAnswer) got() []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]error(nil), s.answers...)
}

// An event written without a Time is sent again with the same one, so the
// chain knows a second delivery for a duplicate.
func TestSecondDeliveryOfAnEventWithoutATime(t *testing.T) {
	t.Parallel()
	chain, err := auditchain.New(t.Context(), tempDB(t))
	if err != nil {
		t.Fatal(err)
	}
	sink := &lostAnswer{chain: chain}
	clk := clock.NewFake(start)
	b := newBuffer(t, tempDB(t), auditbuffer.To(sink), auditbuffer.WithClock(clk))
	e := audit.Event{ID: "a", Action: "a.b", Details: map[string]any{"n": 1, "s": "x"}}
	if err := b.Write(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	run(t, b)
	until(t, clk, func() bool { return status(t, b).Delivered == 1 })
	answers := sink.got()
	if len(answers) != 2 || answers[0] != nil || !errors.Is(answers[1], auditchain.ErrDuplicate) {
		t.Errorf("the chain answered %v, want nil, then ErrDuplicate", answers)
	}
	if st := status(t, b); st.Dead != 0 || st.Pending != 0 {
		t.Errorf("status: %+v", st)
	}
}

// While the event is buffered, a repeat without a Time is the same event,
// although the clock has moved. Another explicit Time is another event.
func TestRepeatWithoutATime(t *testing.T) {
	t.Parallel()
	clk := clock.NewFake(start)
	b := newBuffer(t, tempDB(t), auditbuffer.To(&destination{}), auditbuffer.WithClock(clk))
	bare := audit.Event{ID: "a", Action: "a.b"}
	timed := bare
	timed.Time = start.Add(-time.Hour)
	for i, e := range []audit.Event{bare, bare} {
		if err := b.Write(t.Context(), e); err != nil {
			t.Fatalf("write %d = %v", i, err)
		}
		clk.Advance(time.Minute)
	}
	if err := b.Write(t.Context(), timed); !errors.Is(err, auditbuffer.ErrDuplicate) {
		t.Errorf("Write with another Time = %v, want ErrDuplicate", err)
	}
	other := bare
	other.Reason = "changed"
	if err := b.Write(t.Context(), other); !errors.Is(err, auditbuffer.ErrDuplicate) {
		t.Errorf("Write of another event = %v, want ErrDuplicate", err)
	}
	// The second pending event is the gap event for the first refusal.
	if st := status(t, b); st.Pending != 2 || st.Lost != 2 {
		t.Errorf("status: %+v", st)
	}
}

// Once delivered and forgotten, an event can only be repeated with its Time.
func TestRepeatAfterDeliveryNeedsTheTime(t *testing.T) {
	t.Parallel()
	chain, err := auditchain.New(t.Context(), tempDB(t))
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(start)
	b := newBuffer(t, tempDB(t), auditbuffer.To(chain), auditbuffer.WithClock(clk),
		auditbuffer.WithLevel(delivered), auditbuffer.WithDeliveryWait(24*365*time.Hour))
	run(t, b)
	e := audit.Event{ID: "a", Action: "a.b"}
	if err := b.Write(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	// The row goes after the write has its answer.
	until(t, nil, func() bool { return status(t, b).Delivered == 1 })
	original := e
	original.Time = start
	if err := b.Write(t.Context(), original); err != nil {
		t.Errorf("Write with the original Time = %v", err)
	}
	until(t, nil, func() bool { return status(t, b).Delivered == 2 })
	clk.Advance(time.Minute)
	if err := b.Write(t.Context(), e); !errors.Is(err, auditbuffer.ErrRefused) {
		t.Errorf("Write without a Time = %v, want ErrRefused", err)
	}
}

func TestDiscardKeepsAPendingEvent(t *testing.T) {
	t.Parallel()
	b := newBuffer(t, tempDB(t), auditbuffer.To(&destination{}))
	write(t, b, "a")
	if err := b.Discard(t.Context(), "a", "why"); !errors.Is(err, auditbuffer.ErrNotDead) {
		t.Errorf("Discard of a pending event = %v, want ErrNotDead", err)
	}
	if st := status(t, b); st.Pending != 1 || st.Discarded != 0 {
		t.Errorf("status: %+v", st)
	}
}
