package interactive_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/dialog"
	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
)

const goodID = "11111111-2222-4333-8444-555555555555"

func TestStartRejectsBadSessionID(t *testing.T) {
	t.Parallel()
	for name, id := range map[string]string{
		"flag":      "--dangerously-skip-permissions",
		"traversal": "../../etc/x",
		"short":     "abc",
		"not hex":   "zzzzzzzz-2222-4333-8444-555555555555",
		"no dashes": "11111111222243338444555555555555----",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := coretest.New(t)
			cl := interactive.New(fake.Client(t.Context()))
			_, err := cl.Start(t.Context(), interactive.Spec{Name: "x", SessionID: id, Resume: true})
			if !errors.Is(err, interactive.ErrInvalid) {
				t.Errorf("Start(%q) = %v, want ErrInvalid", id, err)
			}
		})
	}
}

func TestTranscriptIgnoresNonUUIDLabel(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()))
	fake.Add(core.Terminal{Name: "a", Cwd: "/w", Labels: map[string]string{interactive.LabelSession: "../../etc/x"}})
	s, err := cl.Adopt(t.Context(), "a")
	if err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	if got := s.Transcript("/cfg"); got != "" {
		t.Errorf("Transcript = %q, want empty", got)
	}
}

func TestStartLabelSessionWins(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()))
	spec := interactive.Spec{Name: "l", SessionID: goodID, Labels: map[string]string{interactive.LabelSession: "other", "k": "v"}}
	if _, err := cl.Start(t.Context(), spec); err != nil {
		t.Fatalf("Start: %v", err)
	}
	got, _ := fake.Terminal("l")
	if got.Labels[interactive.LabelSession] != goodID || got.Labels["k"] != "v" {
		t.Errorf("labels = %v", got.Labels)
	}
	if spec.Labels[interactive.LabelSession] != "other" {
		t.Error("Start modified the caller's Labels")
	}
}

func TestStartSecretValidation(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		opts   []interactive.Option
		secret string
	}{
		"NUL in value": {nil, "a\x00b"},
		"relative dir": {[]interactive.Option{interactive.WithSecretsDir("rel/dir")}, "x"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := coretest.New(t)
			cl := interactive.New(fake.Client(t.Context()), tt.opts...)
			_, err := cl.Start(t.Context(), interactive.Spec{Name: "s", Launch: settings.Launch{SecretEnv: map[string]string{"TOKEN": tt.secret}}})
			if !errors.Is(err, interactive.ErrInvalid) {
				t.Errorf("Start = %v, want ErrInvalid", err)
			}
		})
	}
}

// A GateNone send into an error state leaves the stale error behind: WaitTurn
// must wait for the turn, not return it.
func TestWaitTurnIgnoresStaleError(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.status(core.StatusError)
	sent, err := r.sess.Send(t.Context(), "retry", interactive.GateNone)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if st, err := r.sess.WaitTurn(ctx, sent.Turn, interactive.PhaseIdle, interactive.PhaseError); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitTurn = %v, %v; want the stale error ignored", st, err)
	}
	done := make(chan interactive.State, 1)
	go func() {
		st, _ := r.sess.WaitTurn(t.Context(), sent.Turn, interactive.PhaseIdle, interactive.PhaseError)
		done <- st
	}()
	r.status(core.StatusWorking)
	r.status(core.StatusError)
	if st := <-done; st.Phase != interactive.PhaseError || st.Turn <= sent.Turn {
		t.Errorf("WaitTurn = %v, want the new error", st)
	}
}

// A line on the screen that changes while the same dialog stays up must not
// make Watch report (and answer) the dialog again.
func TestWatchDedupIgnoresChangingLines(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.fake.SetScreen("agent", permissionScreen)
	seen := make(chan dialog.Result, 8)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- r.sess.Watch(ctx, interactive.WatchInterval(time1ms),
			interactive.OnDialog(func(res dialog.Result) { seen <- res }))
	}()
	<-seen
	r.fake.SetScreen("agent", permissionScreen+"\n spinner 1")
	r.fake.SetScreen("agent", permissionScreen+"\n spinner 2")
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-done //nolint:errcheck // canceled on purpose
	select {
	case res := <-seen:
		t.Errorf("dialog reported again: %v", res)
	default:
	}
}
