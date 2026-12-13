package interactive_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/claude/dialog"
	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
)

// codeModeScreen is a made-up screen of the Code Mode opt-in question.
const codeModeScreen = `────────────────────────────────────────
 Code Mode (experimental)

 Claude writes and runs code to call its tools.

 ❯ No, start without it
   Yes, turn on Code Mode

 Enter to confirm · Esc to start without it
`

const permissionScreen = `────────────────────────────────────────
 Run this command?

   rm -rf build

 ❯ 1. Yes
   2. No

 Enter to confirm · Esc to cancel
`

func TestWatch(t *testing.T) {
	t.Parallel()
	dctx := dialog.Context{Version: "2.1.336", CodeMode: true}
	tests := []struct {
		name     string
		screen   string
		opts     []interactive.WatchOption
		wantKind dialog.Kind
		wantKeys []string
	}{
		{
			name: "classify only", screen: codeModeScreen, wantKind: dialog.Known,
			opts: []interactive.WatchOption{interactive.WithDialogContext(dctx)},
		},
		{
			name: "opted in", screen: codeModeScreen, wantKind: dialog.Known, wantKeys: []string{"down", "enter"},
			opts: []interactive.WatchOption{interactive.WithDialogContext(dctx), interactive.WithAutoAnswer(dialog.IDCodeModeOptIn)},
		},
		{
			name: "other entry opted in", screen: codeModeScreen, wantKind: dialog.Known,
			opts: []interactive.WatchOption{interactive.WithDialogContext(dctx), interactive.WithAutoAnswer(dialog.IDThemePicker)},
		},
		{
			name: "permission never answered", screen: permissionScreen, wantKind: dialog.Unknown,
			opts: []interactive.WatchOption{interactive.WithDialogContext(dctx), interactive.WithAutoAnswer(dialog.IDCodeModeOptIn)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, nil)
			r.fake.SetScreen("agent", tt.screen)
			typed := make(chan []string, 4)
			r.fake.OnInput(func(in coretest.Input) {
				if in.Keys != nil {
					typed <- in.Keys
				}
			})
			seen := make(chan dialog.Result, 8)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			opts := append([]interactive.WatchOption{
				interactive.WithWatchInterval(time1ms),
				interactive.OnDialog(func(r dialog.Result) { seen <- r }),
			}, tt.opts...)
			go func() { done <- r.sess.Watch(ctx, opts...) }()

			res := <-seen
			if res.Kind != tt.wantKind {
				t.Errorf("Kind = %v, want %v", res.Kind, tt.wantKind)
			}
			if tt.wantKeys != nil {
				if got := <-typed; !equal(got, tt.wantKeys) {
					t.Errorf("typed %v, want %v", got, tt.wantKeys)
				}
			}
			// The same dialog is not reported or answered again; a
			// screen change that clears it and brings it back is.
			r.fake.SetScreen("agent", "> ")
			r.fake.SetScreen("agent", tt.screen)
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("Watch = %v, want context.Canceled", err)
			}
			if tt.wantKeys == nil {
				select {
				case k := <-typed:
					t.Errorf("typed %v without being asked to", k)
				default:
				}
			}
		})
	}
}

func TestWatchEndsWhenFinished(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.fake.SetScreen("agent", "> ")
	r.fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonExited})
	if err := r.sess.Watch(t.Context(), interactive.WithWatchInterval(time1ms)); err != nil {
		t.Errorf("Watch = %v, want nil", err)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
