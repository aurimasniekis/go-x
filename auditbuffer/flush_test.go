package auditbuffer_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditbuffer"
	"github.com/aurimasniekis/go-x/clock"
)

// scripted is a destination that calls on before it stores an event. It is
// safe for concurrent use as far as on is.
type scripted struct {
	dest destination
	on   func(ctx context.Context, id string) error

	mu    sync.Mutex
	calls []string
}

func (s *scripted) Write(ctx context.Context, e audit.Event) error {
	s.mu.Lock()
	s.calls = append(s.calls, e.ID)
	s.mu.Unlock()
	if s.on != nil {
		if err := s.on(ctx, e.ID); err != nil {
			return err
		}
	}
	return s.dest.Write(ctx, e)
}

func (s *scripted) called() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func ids(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("evt_%03d", i)
	}
	return out
}

func flush(t *testing.T, b *auditbuffer.Buffer) auditbuffer.Status {
	t.Helper()
	st, err := b.Flush(t.Context())
	if err != nil {
		t.Fatalf("Flush: %v", err)
	}
	return st
}

func TestFlushDrains(t *testing.T) {
	t.Parallel()
	dest := &scripted{}
	b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)))
	want := ids(250) // more than one round
	write(t, b, want...)

	st := flush(t, b)
	if st.Pending != 0 || st.PendingBytes != 0 || st.Dead != 0 || st.Delivered != 250 {
		t.Errorf("status = %+v", st)
	}
	if got := dest.called(); !slices.Equal(got, want) {
		t.Errorf("sent %v, want each event once and in order", got)
	}
	if st := flush(t, b); st.Pending != 0 || len(dest.called()) != 250 {
		t.Errorf("a second Flush sent again: %+v", st)
	}
}

// A destination that is back gets the events without waiting for the delay.
func TestFlushTriesNow(t *testing.T) {
	t.Parallel()
	dest := &scripted{}
	dest.dest.fail(errDown)
	clk := clock.NewFake(start)
	b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clk))
	stop := run(t, b)
	write(t, b, "evt_1", "evt_2")
	until(t, nil, func() bool { return status(t, b).HeadAttempts == 1 })

	dest.dest.fail(nil)
	st := flush(t, b) // the clock never moves
	stop()
	if st.Pending != 0 {
		t.Errorf("status = %+v", st)
	}
	if got, want := dest.called(), []string{"evt_1", "evt_1", "evt_2"}; !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
}

func TestFlushTimeOver(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dest := &scripted{}
	var once sync.Once
	dest.on = func(sending context.Context, id string) error {
		var err error
		if id == "evt_002" {
			once.Do(func() {
				cancel() // the time is over while this one is on its way
				<-sending.Done()
				err = sending.Err()
			})
		}
		return err
	}
	b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)))
	all := ids(5)
	write(t, b, all...)

	st, err := b.Flush(ctx)
	if !errors.Is(err, auditbuffer.ErrNotDelivered) || !errors.Is(err, context.Canceled) {
		t.Errorf("Flush = %v, want ErrNotDelivered and context.Canceled", err)
	}
	// Exactly the rest, and the interrupted delivery is not a failed attempt.
	if st.Pending != 3 || st.Dead != 0 || st.HeadID != "evt_002" || st.HeadAttempts != 0 || st.LastError != "" {
		t.Errorf("status = %+v", st)
	}
	if got := dest.dest.storedIDs(); !slices.Equal(got, all[:2]) {
		t.Errorf("stored %v, want %v", got, all[:2])
	}
	flush(t, b)
	if got := dest.dest.storedIDs(); !slices.Equal(got, all) {
		t.Errorf("stored %v, want %v", got, all)
	}
}

// A deadline that passes during a delivery is not the destination's failure.
func TestFlushDeadlinePassesDuringDelivery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dest := &scripted{on: func(ctx context.Context, _ string) error {
			<-ctx.Done()
			return ctx.Err()
		}}
		b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)))
		write(t, b, "evt_1")
		// Shorter than the limit of one delivery; the time of the bubble is fake.
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		st, err := b.Flush(ctx)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			t.Errorf("Flush = %v, want context.DeadlineExceeded", err)
		}
		if st.Pending != 1 || st.HeadAttempts != 0 || st.LastError != "" {
			t.Errorf("status = %+v", st)
		}
	})
}

func TestFlushContextEnded(t *testing.T) {
	t.Parallel()
	dest := &scripted{}
	b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)))
	ctx, cancel := context.WithDeadline(t.Context(), start) // long past
	defer cancel()
	if st, err := b.Flush(ctx); err != nil || st.Pending != 0 {
		t.Errorf("Flush of an empty buffer = %+v, %v", st, err)
	}
	write(t, b, "evt_1", "evt_2")
	st, err := b.Flush(ctx)
	if !errors.Is(err, auditbuffer.ErrNotDelivered) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Flush = %v, want ErrNotDelivered and context.DeadlineExceeded", err)
	}
	if st.Pending != 2 || len(dest.called()) != 0 {
		t.Errorf("status = %+v, calls %v", st, dest.called())
	}
}

// The time ending with the last delivery is not a failure.
func TestFlushEndsWithTheLastEvent(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dest := &scripted{on: func(context.Context, string) error { cancel(); return nil }}
	b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)))
	write(t, b, "evt_1")
	if st, err := b.Flush(ctx); err != nil || st.Pending != 0 {
		t.Errorf("Flush = %+v, %v", st, err)
	}
}

func TestFlushDestinationFails(t *testing.T) {
	t.Parallel()
	tests := map[string]func() error{
		"error": func() error { return errDown },
		"panic": func() error { panic("boom") },
	}
	for name, fail := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dest := &scripted{on: func(_ context.Context, id string) error {
				if id < "evt_002" {
					return nil
				}
				return fail()
			}}
			b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)))
			all := ids(5)
			write(t, b, all...)

			for attempt := 1; attempt <= 2; attempt++ {
				st, err := b.Flush(t.Context())
				if !errors.Is(err, auditbuffer.ErrNotDelivered) {
					t.Fatalf("Flush = %v, want ErrNotDelivered", err)
				}
				if name == "error" && !errors.Is(err, errDown) {
					t.Errorf("Flush = %v, want the destination's error", err)
				}
				if st.Pending != 3 || st.HeadID != "evt_002" || st.HeadAttempts != attempt {
					t.Errorf("status = %+v", st)
				}
				// One try per Flush.
				if got := len(dest.called()); got != 2+attempt {
					t.Errorf("%d calls, want %d", got, 2+attempt)
				}
			}
		})
	}
}

func TestFlushDeliversWhatArrivesMeanwhile(t *testing.T) {
	t.Parallel()
	var b *auditbuffer.Buffer
	dest := &scripted{on: func(ctx context.Context, id string) error {
		switch id {
		case "evt_1":
			return b.Write(ctx, event("evt_3"))
		case "evt_3": // arrives in a later round
			return b.Write(ctx, event("evt_4"))
		}
		return nil
	}}
	b = newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)))
	write(t, b, "evt_1", "evt_2")
	if st := flush(t, b); st.Pending != 0 {
		t.Errorf("status = %+v", st)
	}
	if got, want := dest.called(), []string{"evt_1", "evt_2", "evt_3", "evt_4"}; !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
}

// Dead events stay as they are; one refused during the Flush joins them.
func TestFlushDeadEvents(t *testing.T) {
	t.Parallel()
	dest := &scripted{on: func(_ context.Context, id string) error {
		if id == "evt_1" || id == "evt_3" {
			return fmt.Errorf("%w: no", audit.ErrInvalidEvent)
		}
		return nil
	}}
	b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)))
	write(t, b, "evt_1", "evt_2")
	if st := flush(t, b); st.Pending != 0 || st.Dead != 1 {
		t.Errorf("status = %+v", st)
	}
	write(t, b, "evt_3", "evt_4")
	if st := flush(t, b); st.Pending != 0 || st.Dead != 2 {
		t.Errorf("status = %+v", st)
	}
	if got, want := dest.called(), []string{"evt_1", "evt_2", "evt_3", "evt_4"}; !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
}

func TestFlushGapEvent(t *testing.T) {
	t.Parallel()
	dest := &scripted{}
	b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)),
		auditbuffer.WithMaxEvents(3), auditbuffer.WithReserve(0))
	write(t, b, "evt_1", "evt_2", "evt_3")
	if err := b.Write(t.Context(), event("evt_4")); !errors.Is(err, auditbuffer.ErrFull) {
		t.Fatalf("Write = %v, want ErrFull", err)
	}
	if st := flush(t, b); st.Pending != 0 {
		t.Errorf("status = %+v", st)
	}
	got := dest.dest.stored()
	if len(got) != 4 || got[3].Action != auditbuffer.ActionGap {
		t.Errorf("stored %+v, want three events and the gap event", got)
	}
}

// The count of lost events is in memory only, so a Flush that cannot deliver
// still stores it.
func TestFlushStoresGapWhenDeliveryFails(t *testing.T) {
	t.Parallel()
	dest := &scripted{}
	dest.dest.fail(errDown)
	b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)),
		auditbuffer.WithMaxEventBytes(200))
	write(t, b, "evt_1")
	big := event("evt_2")
	big.Reason = string(make([]byte, 300))
	if err := b.Write(t.Context(), big); !errors.Is(err, auditbuffer.ErrTooLarge) {
		t.Fatalf("Write = %v, want ErrTooLarge", err)
	}
	st, err := b.Flush(t.Context())
	if !errors.Is(err, errDown) || st.Pending != 2 {
		t.Errorf("Flush = %+v, %v, want the event and the gap event pending", st, err)
	}
}

// Dead events can leave no room for the gap event; Flush still returns.
func TestFlushNoRoomForGap(t *testing.T) {
	t.Parallel()
	dest := &scripted{on: func(context.Context, string) error { return audit.ErrInvalidEvent }}
	b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)),
		auditbuffer.WithMaxEvents(2), auditbuffer.WithReserve(0))
	write(t, b, "evt_1", "evt_2")
	if err := b.Write(t.Context(), event("evt_3")); !errors.Is(err, auditbuffer.ErrFull) {
		t.Fatalf("Write = %v, want ErrFull", err)
	}
	if st := flush(t, b); st.Pending != 0 || st.Dead != 2 || st.Lost != 1 {
		t.Errorf("status = %+v", st)
	}
}

func TestFlushAnswersDeliveredWrite(t *testing.T) {
	t.Parallel()
	dest := &scripted{}
	b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)),
		auditbuffer.WithLevel(func(audit.Event) auditbuffer.Level { return auditbuffer.Delivered }))
	done := make(chan error, 1)
	ctx := t.Context()
	go func() { done <- b.Write(ctx, event("evt_1")) }()
	until(t, nil, func() bool { return status(t, b).Pending == 1 })
	flush(t, b) // Run is not running
	if err := <-done; err != nil {
		t.Errorf("Write = %v", err)
	}
}

func TestFlushWithRun(t *testing.T) {
	t.Parallel()
	dest := &scripted{}
	b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)))
	stop := run(t, b)

	var wg sync.WaitGroup
	ctx := t.Context()
	for w := range 4 {
		wg.Go(func() {
			for i := range 25 {
				if err := b.Write(ctx, event(fmt.Sprintf("evt_%d_%02d", w, i))); err != nil {
					t.Errorf("Write: %v", err)
				}
				if i%5 == 0 {
					if _, err := b.Flush(ctx); err != nil {
						t.Errorf("Flush: %v", err)
					}
				}
			}
		})
	}
	wg.Wait()
	st := flush(t, b)
	stop()
	sent := dest.called()
	slices.Sort(sent)
	if st.Pending != 0 || len(sent) != 100 || len(slices.Compact(sent)) != 100 {
		t.Errorf("pending %d, %d calls, want 100 events sent once each", st.Pending, len(dest.called()))
	}
}

// Run and Flush take turns, and a Flush that waits for Run ends with its
// context.
func TestFlushAndRunTakeTurns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		dest := &scripted{on: func(context.Context, string) error { <-gate; return nil }}
		b := newBuffer(t, tempDB(t), auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)))
		write(t, b, "evt_1")
		stop := run(t, b)
		synctest.Wait() // Run is sending evt_1

		ctx, cancel := context.WithCancel(t.Context())
		gaveUp := make(chan error, 1)
		go func() {
			_, err := b.Flush(ctx)
			gaveUp <- err
		}()
		synctest.Wait() // it waits for its turn
		cancel()
		if err := <-gaveUp; !errors.Is(err, auditbuffer.ErrNotDelivered) || !errors.Is(err, context.Canceled) {
			t.Errorf("Flush = %v, want ErrNotDelivered and context.Canceled", err)
		}

		flushed := make(chan error, 1)
		go func() {
			_, err := b.Flush(t.Context())
			flushed <- err
		}()
		write(t, b, "evt_2")
		synctest.Wait()
		if got := dest.called(); !slices.Equal(got, []string{"evt_1"}) {
			t.Errorf("sent %v while Run held the turn", got)
		}
		close(gate)
		if err := <-flushed; err != nil {
			t.Errorf("Flush = %v", err)
		}
		stop()
		if got, want := dest.called(), []string{"evt_1", "evt_2"}; !slices.Equal(got, want) {
			t.Errorf("sent %v, want %v", got, want)
		}
	})
}

func TestFlushDatabaseError(t *testing.T) {
	t.Parallel()
	db := tempDB(t)
	dest := &scripted{}
	b := newBuffer(t, db, auditbuffer.To(dest), auditbuffer.WithClock(clock.NewFake(start)))
	write(t, b, "evt_1")
	if _, err := db.Write().ExecContext(t.Context(), `CREATE TRIGGER broken BEFORE UPDATE OF published_at ON audit_outbox
BEGIN SELECT RAISE(ABORT, 'broken'); END`); err != nil {
		t.Fatal(err)
	}
	st, err := b.Flush(t.Context())
	if err == nil || errors.Is(err, auditbuffer.ErrNotDelivered) {
		t.Errorf("Flush = %v, want the database error", err)
	}
	if st.Pending != 1 {
		t.Errorf("status = %+v", st)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err := b.Flush(t.Context()); err == nil || st != (auditbuffer.Status{}) {
		t.Errorf("Flush on a closed database = %+v, %v", st, err)
	}
}
