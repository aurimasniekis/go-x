package core_test

import (
	"encoding/json"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core"
)

func baseTerminal(address string) core.Terminal {
	return core.Terminal{
		Address: address, State: core.StateLive, Labels: map[string]string{"team": "a"},
		Cols: 80, Rows: 24, PID: new(10), StatusMS: new(int64(7)),
		Foreground: &core.Foreground{PID: 11, Name: "vim"},
	}
}

func TestViewApply(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		labels  map[string]string
		event   core.Event
		changed bool
		check   func(t *testing.T, v *core.View)
	}{
		{
			name:    "created adds",
			event:   core.Event{Type: core.EventCreated, Seq: 11, Terminal: "t2", Record: &core.Terminal{State: core.StateLive}},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if v.Len() != 2 || v.Terminals()[1].Address != "t2" {
					t.Fatalf("%+v", v.Terminals())
				}
			},
		},
		{
			name:    "restarted replaces",
			event:   core.Event{Type: core.EventRestarted, Seq: 11, Terminal: "t1", Record: &core.Terminal{Address: "t1", PID: new(99)}},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, _ := v.Terminal("t1"); v.Len() != 1 || *got.PID != 99 {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name:    "created without record",
			event:   core.Event{Type: core.EventCreated, Seq: 11, Terminal: "t2"},
			changed: false,
		},
		{
			name: "lost stays live",
			event: core.Event{
				Type: core.EventLost, Seq: 11, Terminal: "t1",
				End: &core.TerminalEnd{Reason: core.ReasonSignaled, Signal: new(9)},
			},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				got, _ := v.Terminal("t1")
				if got.State != core.StateLive || got.PID != nil || got.Foreground != nil || got.Reason != core.ReasonSignaled || *got.Signal != 9 {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name: "finished",
			event: core.Event{
				Type: core.EventFinished, Seq: 11, Terminal: "t1",
				End: &core.TerminalEnd{Reason: core.ReasonExited, ExitCode: new(0), FinishedMS: new(int64(99))},
			},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				got, _ := v.Terminal("t1")
				if got.Live() || got.Foreground != nil || *got.ExitCode != 0 || *got.FinishedMS != 99 || *got.PID != 10 {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name:    "removed",
			event:   core.Event{Type: core.EventRemoved, Seq: 11, Terminal: "t1"},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if _, ok := v.Terminal("t1"); ok || v.Len() != 0 {
					t.Fatal("still held")
				}
			},
		},
		{
			name:    "removed unknown",
			event:   core.Event{Type: core.EventRemoved, Seq: 11, Terminal: "t9"},
			changed: false,
		},
		{
			name:    "keep",
			event:   core.Event{Type: core.EventKeep, Seq: 11, Terminal: "t1", Keep: new(true)},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, _ := v.Terminal("t1"); !got.Keep {
					t.Fatal("keep not set")
				}
			},
		},
		{
			name: "status with timestamp",
			event: core.Event{
				Type: core.EventStatus, Seq: 11, Terminal: "t1",
				Status: &core.StatusChange{Status: &core.Status{State: core.StatusBlocked}, Reported: true, StatusMS: new(int64(50))},
			},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, _ := v.Terminal("t1"); got.Status.State != core.StatusBlocked || !got.Reported || *got.StatusMS != 50 {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name: "status from an older core keeps the timestamp",
			event: core.Event{
				Type: core.EventStatus, Seq: 11, Terminal: "t1", Data: json.RawMessage(`{"status":null}`),
				Status: &core.StatusChange{},
			},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, _ := v.Terminal("t1"); got.Status != nil || *got.StatusMS != 7 {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name: "status null timestamp clears it",
			event: core.Event{
				Type: core.EventStatus, Seq: 11, Terminal: "t1", Data: json.RawMessage(`{"status":null,"status_ms":null}`),
				Status: &core.StatusChange{},
			},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, _ := v.Terminal("t1"); got.StatusMS != nil {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name:    "turn",
			event:   core.Event{Type: core.EventTurn, Seq: 11, Terminal: "t1", Turn: &core.TurnChange{Turn: 4, State: core.StatusIdle}},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, _ := v.Terminal("t1"); got.Turn != 4 {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name:    "title",
			event:   core.Event{Type: core.EventTitle, Seq: 11, Terminal: "t1", Title: new("build")},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, _ := v.Terminal("t1"); got.Title != "build" {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name:    "size",
			event:   core.Event{Type: core.EventSize, Seq: 11, Terminal: "t1", Size: &core.Size{Cols: 120, Rows: 40}},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, _ := v.Terminal("t1"); got.Cols != 120 || got.Rows != 40 {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name:    "foreground null",
			event:   core.Event{Type: core.EventForeground, Seq: 11, Terminal: "t1"},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, _ := v.Terminal("t1"); got.Foreground != nil {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name:    "labels replace",
			event:   core.Event{Type: core.EventLabels, Seq: 11, Terminal: "t1", Labels: map[string]string{"x": "y"}},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, _ := v.Terminal("t1"); len(got.Labels) != 1 || got.Labels["x"] != "y" {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name:    "labels leave a filtered view",
			labels:  map[string]string{"team": "a"},
			event:   core.Event{Type: core.EventLabels, Seq: 11, Terminal: "t1", Labels: map[string]string{"team": "b"}},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if v.Len() != 0 {
					t.Fatal("still held")
				}
			},
		},
		{
			name:   "labels add a newly matching record",
			labels: map[string]string{"team": "a"},
			event: core.Event{
				Type: core.EventLabels, Seq: 11, Terminal: "t5", Labels: map[string]string{"team": "a"},
				Record: &core.Terminal{State: core.StateLive},
			},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, ok := v.Terminal("t5"); !ok || got.Labels["team"] != "a" {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name:    "labels for an unknown terminal",
			event:   core.Event{Type: core.EventLabels, Seq: 11, Terminal: "t5", Labels: map[string]string{}},
			changed: false,
		},
		{
			name:    "labels without data",
			event:   core.Event{Type: core.EventLabels, Seq: 11, Terminal: "t1"},
			changed: false,
		},
		{
			name:    "old event is dropped",
			event:   core.Event{Type: core.EventTitle, Seq: 10, Terminal: "t1", Title: new("old")},
			changed: false,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if got, _ := v.Terminal("t1"); got.Title != "" || v.Seq() != 10 {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name:    "event for an unknown terminal",
			event:   core.Event{Type: core.EventTitle, Seq: 11, Terminal: "t9", Title: new("x")},
			changed: false,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if v.Seq() != 11 {
					t.Fatalf("seq %d", v.Seq())
				}
			},
		},
		{
			name:    "doc changes no terminal",
			event:   core.Event{Type: core.EventDoc, Seq: 11, Doc: &core.DocChange{Name: "d", Version: 1}},
			changed: false,
		},
		{
			name:    "unknown type",
			event:   core.Event{Type: "future", Seq: 11, Terminal: "t1"},
			changed: false,
		},
		{
			name:    "heartbeat",
			event:   core.Event{Type: core.EventHeartbeat, Seq: 50},
			changed: false,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if v.Seq() != 10 {
					t.Fatalf("seq %d", v.Seq())
				}
			},
		},
		{
			name: "missed replaces everything",
			event: core.Event{
				Type: core.EventMissed, Seq: 57,
				Missed: &core.Snapshot{Seq: 57, Terminals: []core.Terminal{baseTerminal("t3"), baseTerminal("t4")}},
			},
			changed: true,
			check: func(t *testing.T, v *core.View) {
				t.Helper()
				if v.Seq() != 57 || v.Len() != 2 || v.Terminals()[0].Address != "t3" {
					t.Fatalf("%d %+v", v.Seq(), v.Terminals())
				}
				if _, ok := v.Terminal("t1"); ok {
					t.Fatal("t1 kept")
				}
			},
		},
		{
			name:    "missed without snapshot",
			event:   core.Event{Type: core.EventMissed, Seq: 57},
			changed: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			v := core.NewView(core.Snapshot{Seq: 10, Terminals: []core.Terminal{baseTerminal("t1")}, Labels: tt.labels})
			if got := v.Apply(tt.event); got != tt.changed {
				t.Fatalf("Apply = %v, want %v", got, tt.changed)
			}
			if tt.check != nil {
				tt.check(t, v)
			}
		})
	}
}

func TestViewMissingWhenEmpty(t *testing.T) {
	t.Parallel()
	v := core.NewView(core.Snapshot{})
	if _, ok := v.Terminal("t1"); ok || v.Len() != 0 || len(v.Terminals()) != 0 {
		t.Fatal("empty view holds terminals")
	}
}
