package interactive_test

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/dialog"
	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
	"github.com/aurimasniekis/go-x/hostexec"
)

func TestOptionsAndMessages(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	var logs bytes.Buffer
	cl := interactive.New(fake.Client(t.Context()),
		interactive.WithHost(hostexec.Local()), interactive.WithHost(nil), interactive.WithBinary(""),
		interactive.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))), interactive.WithLogger(nil),
		interactive.WithPollInterval(0), interactive.WithShim(interactive.ShimPOSIX()))
	if _, err := cl.Start(t.Context(), interactive.Spec{Name: "x", SessionID: "11111111-2222-4333-8444-555555555555"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got, _ := fake.Terminal("x"); got.Argv[0] != "claude" {
		t.Errorf("argv = %q, want the default binary", got.Argv)
	}

	ge := &interactive.GateError{Gate: interactive.GateIdle, State: interactive.State{Phase: interactive.PhaseWorking}}
	if got := ge.Error(); !strings.Contains(got, "working") || !strings.Contains(got, "idle") {
		t.Errorf("GateError = %q", got)
	}
	if got := interactive.Gate(9).String(); got != "gate(9)" {
		t.Errorf("Gate(9) = %q", got)
	}
}

func TestUnknownTerminal(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonExited})
	// A removed terminal is not found by name any more.
	gone := interactive.New(r.c)
	s, err := gone.Adopt(t.Context(), r.addr)
	if !errors.Is(err, interactive.ErrFinished) || s != nil {
		t.Fatalf("Adopt = %v, %v", s, err)
	}
	ghost := r.sess
	r.fake.FailNext("terminal.get", core.Error{Kind: core.KindNotFound, Message: "gone"})
	if _, err := ghost.State(t.Context()); core.KindOf(err) != core.KindNotFound {
		t.Errorf("State = %v, want not_found", err)
	}
	r.fake.FailNext("terminal.read", core.Error{Kind: core.KindNotFound, Message: "gone"})
	if _, err := ghost.Screen(t.Context(), 0); core.KindOf(err) != core.KindNotFound {
		t.Errorf("Screen = %v, want not_found", err)
	}
	r.fake.FailNext("terminal.get", core.Error{Kind: core.KindNotFound, Message: "gone"})
	if _, err := ghost.Wait(t.Context()); core.KindOf(err) != core.KindNotFound {
		t.Errorf("Wait = %v, want not_found", err)
	}
	r.fake.FailNext("terminal.get", core.Error{Kind: core.KindNotFound, Message: "gone"})
	if _, err := ghost.Stop(t.Context(), 0); core.KindOf(err) != core.KindNotFound {
		t.Errorf("Stop = %v, want not_found", err)
	}
	r.fake.FailNext("terminal.get", core.Error{Kind: core.KindNotFound, Message: "gone"})
	if err := ghost.Watch(t.Context()); core.KindOf(err) != core.KindNotFound {
		t.Errorf("Watch = %v, want not_found", err)
	}
}

func TestWatchCustomRegistry(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.fake.SetScreen("agent", codeModeScreen)
	// An empty registry recognizes nothing: the dialog is unknown.
	seen := make(chan dialog.Result, 1)
	ctx := t.Context()
	go func() {
		_ = r.sess.Watch(ctx, interactive.WatchInterval(time1ms), interactive.WatchRegistry([]dialog.Entry{}),
			interactive.OnDialog(func(res dialog.Result) {
				select {
				case seen <- res:
				default:
				}
			}))
	}()
	if res := <-seen; res.Kind != dialog.Unknown || res.ID != dialog.UnknownID {
		t.Errorf("Result = %+v, want unknown", res)
	}
}

func TestStopKillsWhenInterruptFails(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.status(core.StatusIdle)
	r.fake.FailNext("terminal.interrupt", core.Error{Kind: core.KindUnavailable, Message: "busy"})
	end, err := r.sess.Stop(t.Context(), time.Hour)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if end.Reason != core.ReasonKilled {
		t.Errorf("end = %+v, want killed", end)
	}
}
