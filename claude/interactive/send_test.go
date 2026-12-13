package interactive_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
)

func TestSendGates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status *core.StatusState
		bg     bool
		gate   interactive.Gate
		sent   bool
		ifWord core.StatusState
	}{
		{name: "idle with GateIdle", status: new(core.StatusIdle), gate: interactive.GateIdle, sent: true, ifWord: core.StatusIdle},
		{name: "done with GateIdle", status: new(core.StatusDone), gate: interactive.GateIdle, sent: true},
		{name: "background with GateIdle", status: new(core.StatusIdle), bg: true, gate: interactive.GateIdle, sent: true, ifWord: core.StatusIdle},
		{name: "working with GateIdle", status: new(core.StatusWorking), gate: interactive.GateIdle},
		{name: "working with GateQueued", status: new(core.StatusWorking), gate: interactive.GateQueued, sent: true, ifWord: core.StatusWorking},
		{name: "idle with GateQueued", status: new(core.StatusIdle), gate: interactive.GateQueued, sent: true, ifWord: core.StatusIdle},
		{name: "blocked with GateQueued", status: new(core.StatusBlocked), gate: interactive.GateQueued},
		{name: "starting with GateIdle", gate: interactive.GateIdle},
		{name: "error with GateQueued", status: new(core.StatusError), gate: interactive.GateQueued},
		{name: "working with GateNone", status: new(core.StatusWorking), gate: interactive.GateNone, sent: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, nil)
			if tt.status != nil {
				r.status(*tt.status)
			}
			if tt.bg {
				r.fake.SetRecord("agent", "bg", &core.Status{State: core.StatusWorking})
			}
			st, err := r.sess.Send(t.Context(), "hello", tt.gate)
			sent := r.fake.Sent("agent")
			if tt.sent {
				if err != nil {
					t.Fatalf("Send: %v", err)
				}
				if st.Phase == "" {
					t.Errorf("Send returned the zero state")
				}
				if len(sent) != 1 || sent[0].Text != "hello" || sent[0].If != tt.ifWord {
					t.Errorf("sent = %+v, want one message with If %q", sent, tt.ifWord)
				}
				return
			}
			var ge *interactive.GateError
			if !errors.As(err, &ge) || !errors.Is(err, interactive.ErrNotReady) {
				t.Fatalf("Send error = %v, want a GateError", err)
			}
			if ge.Gate != tt.gate {
				t.Errorf("GateError.Gate = %v, want %v", ge.Gate, tt.gate)
			}
			if len(sent) != 0 {
				t.Errorf("sent = %+v, want nothing typed", sent)
			}
		})
	}
}

func TestSendRetriesOnStatusMismatch(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.status(core.StatusIdle)
	r.fake.FailNext("terminal.send", core.Error{Kind: core.KindStatusMismatch, Message: "status changed"})
	if _, err := r.sess.Send(t.Context(), "again", interactive.GateIdle); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := r.fake.Sent("agent"); len(got) != 1 {
		t.Errorf("sent = %+v, want one message after the retry", got)
	}

	// A second mismatch in a row is the core's answer.
	r.fake.FailNext("terminal.send", core.Error{Kind: core.KindStatusMismatch})
	r.fake.FailNext("terminal.send", core.Error{Kind: core.KindStatusMismatch})
	_, err := r.sess.Send(t.Context(), "again", interactive.GateIdle)
	if core.KindOf(err) != core.KindStatusMismatch {
		t.Errorf("Send error = %v, want status_mismatch", err)
	}
}

func TestSendFinished(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonExited})
	for _, g := range []interactive.Gate{interactive.GateIdle, interactive.GateNone} {
		if _, err := r.sess.Send(t.Context(), "x", g); !errors.Is(err, interactive.ErrFinished) {
			t.Errorf("Send(%v) = %v, want ErrFinished", g, err)
		}
	}
	if err := r.sess.Keys(t.Context(), "enter"); !errors.Is(err, interactive.ErrFinished) {
		t.Errorf("Keys = %v, want ErrFinished", err)
	}
	if _, err := r.sess.Interrupt(t.Context()); !errors.Is(err, interactive.ErrFinished) {
		t.Errorf("Interrupt = %v, want ErrFinished", err)
	}
}

func TestKeysScreenInterrupt(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.status(core.StatusWorking)
	r.fake.SetScreen("agent", "> thinking")
	if err := r.sess.Keys(t.Context(), "down", "enter"); err != nil {
		t.Fatalf("Keys: %v", err)
	}
	if got := r.fake.Keys("agent"); len(got) != 1 || len(got[0]) != 2 || got[0][0] != "down" {
		t.Errorf("keys = %v", got)
	}
	scr, err := r.sess.Screen(t.Context(), 5)
	if err != nil || scr.Text != "> thinking" {
		t.Errorf("Screen = %+v, %v", scr, err)
	}
	r.fake.OnInput(func(in coretest.Input) {
		if in.Interrupt {
			r.status(core.StatusIdle)
		}
	})
	out, err := r.sess.Interrupt(t.Context())
	if err != nil || out != core.OutcomeStopped {
		t.Errorf("Interrupt = %v, %v; want stopped", out, err)
	}
}

func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.status(core.StatusIdle)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := r.sess.State(t.Context()); err != nil {
				t.Errorf("State: %v", err)
			}
			if _, err := r.sess.Send(t.Context(), "x", interactive.GateQueued); err != nil {
				t.Errorf("Send: %v", err)
			}
			if _, err := r.sess.Screen(t.Context(), 0); err != nil {
				t.Errorf("Screen: %v", err)
			}
		})
	}
	wg.Wait()
	if got := len(r.fake.Sent("agent")); got != 8 {
		t.Errorf("sent %d messages, want 8", got)
	}
}

// TestSendReturnsTurnOfTheSend: another turn runs while the core holds the
// text; the returned state carries the core's turn, so WaitTurn waits for the
// message's own turn.
func TestSendReturnsTurnOfTheSend(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.status(core.StatusIdle)
	r.fake.OnInput(func(in coretest.Input) {
		if in.Send != nil {
			r.status(core.StatusWorking)
			r.status(core.StatusIdle)
		}
	})
	sent, err := r.sess.Send(t.Context(), "go", interactive.GateIdle)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	cur, err := r.sess.State(t.Context())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if cur.Turn <= sent.Turn {
		t.Fatalf("setup: turn %d did not pass the send's %d", cur.Turn, sent.Turn)
	}
	if st, err := r.sess.WaitTurn(t.Context(), sent.Turn, interactive.PhaseIdle); err != nil || st.Turn != cur.Turn {
		t.Errorf("WaitTurn = %v, %v", st, err)
	}
}
