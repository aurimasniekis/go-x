package auditbuffer_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditbuffer"
	"github.com/aurimasniekis/go-x/outbox"
)

// A destination that ignores its deadline holds Run, and GiveUp refuses the
// event while it is being sent. A restarted process gives it up before Run.
func TestDestinationThatIgnoresItsDeadline(t *testing.T) {
	t.Parallel()
	db := tempDB(t)
	called, release := make(chan struct{}), make(chan struct{})
	stuck := newBuffer(t, db, auditbuffer.To(audit.SinkFunc(func(context.Context, audit.Event) error {
		close(called)
		<-release
		return errDown
	})))
	write(t, stuck, "a", "b")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- stuck.Run(ctx) }()
	t.Cleanup(func() { // runs before the database is closed
		close(release)
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want context.Canceled", err)
		}
	})
	<-called
	cancel()
	if err := stuck.GiveUp(t.Context(), "a", "hangs"); !errors.Is(err, outbox.ErrBeingSent) {
		t.Errorf("GiveUp while the call lasts = %v, want ErrBeingSent", err)
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned %v during the call", err)
	default:
	}
	if st := status(t, stuck); st.HeadID != "a" || st.HeadAttempts != 0 {
		t.Errorf("status: %+v", st)
	}

	dst := &destination{}
	restarted := newBuffer(t, db, auditbuffer.To(dst))
	if err := restarted.GiveUp(t.Context(), "a", "hangs"); err != nil {
		t.Fatalf("GiveUp before Run = %v", err)
	}
	run(t, restarted)
	until(t, nil, func() bool { return status(t, restarted).Delivered == 1 })
	if ids := dst.storedIDs(); len(ids) != 1 || ids[0] != "b" {
		t.Errorf("delivered %v, want b", ids)
	}
}
