package interactive_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/herdr/core"
)

func TestClassify(t *testing.T) {
	t.Parallel()
	live := func(s *core.Status, recs map[string]core.Status) core.Terminal {
		return core.Terminal{State: core.StateLive, Status: s, Records: recs, Turn: 3}
	}
	working := core.Status{State: core.StatusWorking}
	tests := []struct {
		name string
		term core.Terminal
		want interactive.State
	}{
		{"finished", core.Terminal{State: core.StateFinished, Status: &working}, interactive.State{Phase: interactive.PhaseFinished}},
		{"never reported", live(nil, nil), interactive.State{Phase: interactive.PhaseStarting, Turn: 3}},
		{"idle", live(&core.Status{State: core.StatusIdle}, nil), interactive.State{Phase: interactive.PhaseIdle, Turn: 3}},
		{"working", live(&working, nil), interactive.State{Phase: interactive.PhaseWorking, Turn: 3}},
		{"done", live(&core.Status{State: core.StatusDone}, nil), interactive.State{Phase: interactive.PhaseDone, Turn: 3}},
		{"error", live(&core.Status{State: core.StatusError}, nil), interactive.State{Phase: interactive.PhaseError, Turn: 3}},
		{
			"blocked", live(&core.Status{State: core.StatusBlocked, Kind: core.BlockedPermission}, nil),
			interactive.State{Phase: interactive.PhaseBlocked, Kind: core.BlockedPermission, Turn: 3},
		},
		{
			"idle with a working record", live(&core.Status{State: core.StatusIdle}, map[string]core.Status{"bg": working}),
			interactive.State{Phase: interactive.PhaseBackground, Turn: 3},
		},
		{
			"idle with an idle record", live(&core.Status{State: core.StatusIdle}, map[string]core.Status{"bg": {State: core.StatusIdle}}),
			interactive.State{Phase: interactive.PhaseIdle, Turn: 3},
		},
		{"unknown word", live(&core.Status{State: "dreaming"}, nil), interactive.State{Phase: interactive.PhaseStarting, Turn: 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := interactive.Classify(tt.term); got != tt.want {
				t.Errorf("Classify = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestStateString(t *testing.T) {
	t.Parallel()
	if got := (interactive.State{Phase: interactive.PhaseBlocked, Kind: core.BlockedAuth}).String(); got != "blocked:auth" {
		t.Errorf("String = %q", got)
	}
	if got := (interactive.State{Phase: interactive.PhaseIdle}).String(); got != "idle" {
		t.Errorf("String = %q", got)
	}
	if got := interactive.GateQueued.String(); got != "queued" {
		t.Errorf("Gate.String = %q", got)
	}
}

func BenchmarkClassify(b *testing.B) {
	term := core.Terminal{
		State: core.StateLive, Status: &core.Status{State: core.StatusIdle},
		Records: map[string]core.Status{"a": {State: core.StatusIdle}, "b": {State: core.StatusIdle}},
	}
	for b.Loop() {
		_ = interactive.Classify(term)
	}
}
