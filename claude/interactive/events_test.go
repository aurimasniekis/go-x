package interactive_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
)

func TestEventsSequence(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	var phases []interactive.Phase
	var kinds []interactive.EventKind
	step := 0
	var end *core.TerminalEnd
	for ev, err := range r.sess.Events(t.Context()) {
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		kinds = append(kinds, ev.Kind)
		if ev.Kind == interactive.EventState || ev.Kind == interactive.EventFinished {
			phases = append(phases, ev.State.Phase)
		}
		// Each step is taken after the event of the one before arrived,
		// so the subscription is open and nothing is coalesced.
		switch {
		case ev.Kind == interactive.EventState && step == 0:
			step++
			r.status(core.StatusWorking)
		case ev.Kind == interactive.EventState && ev.State.Phase == interactive.PhaseWorking:
			r.fake.SetTitle("agent", "fixing")
		case ev.Kind == interactive.EventTitle:
			r.status(core.StatusIdle)
		case ev.Kind == interactive.EventTurn:
			code := 0
			r.fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonExited, ExitCode: &code})
		}
		if ev.Kind == interactive.EventFinished {
			end = ev.End
		}
	}
	wantPhases := []interactive.Phase{interactive.PhaseStarting, interactive.PhaseWorking, interactive.PhaseIdle, interactive.PhaseFinished}
	if len(phases) != len(wantPhases) {
		t.Fatalf("phases = %v (kinds %v), want %v", phases, kinds, wantPhases)
	}
	for i := range phases {
		if phases[i] != wantPhases[i] {
			t.Fatalf("phases = %v (kinds %v), want %v", phases, kinds, wantPhases)
		}
	}
	if end == nil || end.Reason != core.ReasonExited || end.ExitCode == nil || *end.ExitCode != 0 {
		t.Errorf("end = %+v", end)
	}
	if kinds[len(kinds)-1] != interactive.EventFinished {
		t.Errorf("last event = %v, want finished", kinds[len(kinds)-1])
	}
}

func TestEventsContextEnds(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var got error
	for ev, err := range r.sess.Events(ctx) {
		if err != nil {
			got = err
			break
		}
		if ev.Kind == interactive.EventState {
			cancel()
		}
	}
	if !errors.Is(got, context.Canceled) {
		t.Errorf("Events error = %v, want context.Canceled", got)
	}
}

func TestEventsConnectionLost(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	var got error
	for ev, err := range r.sess.Events(t.Context()) {
		if err != nil {
			got = err
			break
		}
		if ev.Kind == interactive.EventState {
			_ = r.fake.Close()
		}
	}
	if !errors.Is(got, core.ErrConnectionLost) {
		t.Errorf("Events error = %v, want ErrConnectionLost", got)
	}
}

func TestWait(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prepare func(r *rig)
		until   []interactive.Phase
		drive   func(r *rig)
		want    interactive.Phase
		wantErr error
	}{
		{name: "already idle", prepare: func(r *rig) { r.status(core.StatusIdle) }, want: interactive.PhaseIdle},
		{
			name: "default waits for settled", prepare: func(r *rig) { r.status(core.StatusWorking) },
			drive: func(r *rig) { r.status(core.StatusDone) }, want: interactive.PhaseDone,
		},
		{
			name: "blocked is settled", prepare: func(r *rig) { r.status(core.StatusWorking) },
			drive: func(r *rig) {
				r.fake.SetStatus("agent", core.Status{State: core.StatusBlocked, Kind: core.BlockedPermission})
			},
			want: interactive.PhaseBlocked,
		},
		{
			name: "explicit phase", until: []interactive.Phase{interactive.PhaseWorking}, prepare: func(r *rig) { r.status(core.StatusIdle) },
			drive: func(r *rig) { r.status(core.StatusWorking) }, want: interactive.PhaseWorking,
		},
		{
			name: "finished when not wanted", until: []interactive.Phase{interactive.PhaseWorking},
			prepare: func(r *rig) { r.status(core.StatusIdle) },
			drive:   func(r *rig) { r.fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonKilled}) },
			want:    interactive.PhaseFinished, wantErr: interactive.ErrFinished,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, nil)
			tt.prepare(r)
			done := make(chan struct{})
			var st interactive.State
			var err error
			go func() {
				defer close(done)
				st, err = r.sess.Wait(t.Context(), tt.until...)
			}()
			if tt.drive != nil {
				// Whether the subscription is open yet or not, the
				// state Wait sees ends in the driven one.
				tt.drive(r)
			}
			<-done
			if !errors.Is(err, tt.wantErr) || st.Phase != tt.want {
				t.Errorf("Wait = %v, %v; want %v, %v", st, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestWaitPollsWithoutEvents(t *testing.T) {
	t.Parallel()
	r := newRig(t, []coretest.Option{coretest.WithoutMethods("events.subscribe")})
	r.status(core.StatusWorking)
	done := make(chan interactive.State, 1)
	go func() {
		st, err := r.sess.Wait(t.Context())
		if err != nil {
			t.Errorf("Wait: %v", err)
		}
		done <- st
	}()
	r.status(core.StatusIdle)
	if st := <-done; st.Phase != interactive.PhaseIdle {
		t.Errorf("Wait = %v, want idle", st)
	}
}

func TestStop(t *testing.T) {
	t.Parallel()
	t.Run("exits on interrupt", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		r.status(core.StatusWorking)
		var interrupted atomic.Bool
		r.fake.OnInput(func(in coretest.Input) {
			if in.Interrupt {
				interrupted.Store(true)
				code := 130
				r.fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonExited, ExitCode: &code})
			}
		})
		end, err := r.sess.Stop(t.Context(), time.Minute)
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if end.Reason != core.ReasonExited || end.ExitCode == nil || *end.ExitCode != 130 {
			t.Errorf("end = %+v, want exited 130", end)
		}
		if !interrupted.Load() {
			t.Error("Stop did not interrupt first")
		}
	})
	t.Run("killed after the grace", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		r.status(core.StatusIdle)
		end, err := r.sess.Stop(t.Context(), 20*time.Millisecond)
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if end.Reason != core.ReasonKilled {
			t.Errorf("end = %+v, want killed", end)
		}
		if got, _ := r.fake.Terminal("agent"); got.Live() {
			t.Error("terminal still live")
		}
	})
	t.Run("already finished", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		r.fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonExited})
		end, err := r.sess.Stop(t.Context(), time.Minute)
		if err != nil || end.Reason != core.ReasonExited {
			t.Errorf("Stop = %+v, %v", end, err)
		}
		if got := r.fake.Interrupts("agent"); got != 0 {
			t.Errorf("interrupts = %d, want 0", got)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, nil)
		r.status(core.StatusIdle)
		ctx, cancel := context.WithCancel(t.Context())
		r.fake.OnInput(func(in coretest.Input) {
			if in.Interrupt {
				cancel()
			}
		})
		if _, err := r.sess.Stop(ctx, time.Minute); !errors.Is(err, context.Canceled) {
			t.Errorf("Stop = %v, want context.Canceled", err)
		}
		if got, _ := r.fake.Terminal("agent"); !got.Live() {
			t.Error("a canceled Stop killed the terminal")
		}
	})
}

// TestWaitTurn changes the status only after Send has returned, as Claude Code
// does: Wait sees the idle state from before the turn, WaitTurn waits for the
// turn.
func TestWaitTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.status(core.StatusIdle)
	sent, err := r.sess.Send(t.Context(), "go", interactive.GateIdle)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if sent.Phase != interactive.PhaseIdle {
		t.Fatalf("Send saw %v, want idle", sent)
	}
	if st, err := r.sess.Wait(t.Context(), interactive.PhaseIdle); err != nil || st.Turn != sent.Turn {
		t.Fatalf("Wait = %v, %v; want the stale idle state at once", st, err)
	}

	done := make(chan interactive.State, 1)
	go func() {
		st, err := r.sess.WaitTurn(t.Context(), sent.Turn, interactive.PhaseIdle)
		if err != nil {
			t.Errorf("WaitTurn: %v", err)
		}
		done <- st
	}()
	select {
	case st := <-done:
		t.Fatalf("WaitTurn returned %v before the turn ran", st)
	case <-time.After(20 * time.Millisecond):
	}
	r.status(core.StatusWorking)
	r.status(core.StatusIdle)
	if st := <-done; st.Phase != interactive.PhaseIdle || st.Turn != sent.Turn+1 {
		t.Errorf("WaitTurn = %v, want idle at turn %d", st, sent.Turn+1)
	}
}

func TestWaitTurnReturnsAttentionStates(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.status(core.StatusIdle)
	sent, err := r.sess.Send(t.Context(), "go", interactive.GateIdle)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	go func() {
		r.status(core.StatusWorking)
		r.fake.SetStatus("agent", core.Status{State: core.StatusBlocked, Kind: core.BlockedPermission})
	}()
	st, err := r.sess.WaitTurn(t.Context(), sent.Turn, interactive.PhaseIdle, interactive.PhaseBlocked)
	if err != nil || st.Phase != interactive.PhaseBlocked {
		t.Errorf("WaitTurn = %v, %v; want blocked", st, err)
	}
}
