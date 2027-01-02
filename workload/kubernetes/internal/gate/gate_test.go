package gate_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
)

var (
	required   = probe.Target{Name: "gw", Kind: probe.TCP, Address: "192.0.2.1:80", Guarantee: isolation.GatewayReachable}
	prohibited = probe.Target{Name: "out", Kind: probe.TCP, Address: "192.0.2.2:80", Guarantee: isolation.NoDirectTCP4}
)

// step is what the gate reads and sees in one round.
type step struct {
	uid, release, goes string
	gateway, outside   probe.Outcome
}

// play runs the gate over the steps, repeating the last, and returns the
// events and the number of rounds.
func play(t *testing.T, steps []step) (events []string, rounds int, err error) {
	t.Helper()
	now := time.Unix(0, 0)
	var out bytes.Buffer
	at := func() step { return steps[min(rounds, len(steps)-1)] }
	control := []probe.Observation{{Target: prohibited, Outcome: probe.Reached, TimeoutMillis: 100}}
	err = gate.Run(t.Context(), gate.Config{
		Rounds: 3, Deadline: 10 * time.Second, Interval: time.Second, UID: "me",
		Read: func() (gate.Input, bool, error) {
			s := at()
			return gate.Input{
				Required: []probe.Target{required}, Prohibited: []probe.Target{prohibited}, Control: control,
				Must: []string{"out"}, UID: s.uid, Release: s.release, Go: s.goes, TimeoutMillis: 100,
			}, true, nil
		},
		Probe: func(_ context.Context, in probe.Input) (probe.Output, error) {
			s := at()
			rounds++
			result := func(target probe.Target, o probe.Outcome, req bool) probe.Result {
				return probe.Result{Target: target, Outcome: o, TimeoutMillis: 100, Required: req}
			}
			return probe.Output{Results: []probe.Result{
				result(required, s.gateway, true), result(prohibited, s.outside, false),
			}}.Judge(in.Control), nil
		},
		Now: func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error {
			now = now.Add(d)
			if rounds > 100 {
				return errors.New("does not end")
			}
			return nil
		},
		Out: &out,
	})
	d := json.NewDecoder(&out)
	for d.More() {
		var e gate.Event
		if derr := d.Decode(&e); derr != nil {
			t.Fatal(derr)
		}
		events = append(events, e.Event)
	}
	return events, rounds, err
}

func TestRun(t *testing.T) {
	t.Parallel()
	clean := step{gateway: probe.Reached, outside: probe.Blocked}
	released := step{"me", "r", "", probe.Reached, probe.Blocked}
	let := step{"me", "r", "r", probe.Reached, probe.Blocked}
	dirty := step{gateway: probe.Reached, outside: probe.Reached}
	tests := map[string]struct {
		steps  []step
		events string
		rounds int
		passes bool
	}{
		"released and let go":   {[]step{released, released, released, let}, "clean passed", 4, true},
		"never passes":          {[]step{dirty}, "failed", 11, false},
		"gateway never answers": {[]step{{gateway: probe.TimedOut, outside: probe.Blocked}}, "failed", 11, false},
		"clean rounds in a row": {[]step{released, released, dirty, released, released, released, let}, "clean passed", 7, true},
		"ready, then reached":   {[]step{clean, clean, clean, dirty}, "ready failed", 4, false},
		"go without clean rounds": {
			[]step{let, let, {"me", "r", "r", probe.Reached, probe.Reached}},
			"failed", 11, false,
		},
		"release of another Pod": {
			[]step{{"you", "r", "r", probe.Reached, probe.Blocked}, clean, clean, dirty},
			"ready failed", 4, false,
		},
		"what came before the release": {
			[]step{clean, clean, clean, released, released, released, let},
			"ready clean passed", 7, true,
		},
		"go of another release": {
			[]step{released, released, released, {"me", "r", "old", probe.Reached, probe.Blocked}, dirty},
			"clean failed", 5, false,
		},
		"dirty round after the go": {
			[]step{released, released, released, {"me", "r", "r", probe.TimedOut, probe.Blocked}, let},
			"clean passed", 5, true,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			events, rounds, err := play(t, test.steps)
			if got := strings.Join(events, " "); got != test.events || rounds != test.rounds || (err == nil) != test.passes {
				t.Errorf("events %q after %d rounds, %v; want %q after %d", got, rounds, err, test.events, test.rounds)
			}
			if !test.passes && !errors.Is(err, gate.ErrRefused) {
				t.Errorf("error %v", err)
			}
		})
	}
}

// TestRunWaitsForTheInput: the time of the rounds starts with the first input,
// and the wait for it is bounded too.
func TestRunWaitsForTheInput(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		after time.Duration
		want  time.Duration
	}{
		"late input":  {after: 15 * time.Second, want: 25 * time.Second},
		"never input": {after: time.Hour, want: 20 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Unix(0, 0)
			err := gate.Run(t.Context(), gate.Config{
				Rounds: 3, Deadline: 10 * time.Second, Interval: time.Second, Out: &bytes.Buffer{},
				Read: func() (gate.Input, bool, error) {
					return gate.Input{Required: []probe.Target{required}}, !now.Before(time.Unix(0, 0).Add(test.after)), nil
				},
				Probe: func(context.Context, probe.Input) (probe.Output, error) { return probe.Output{}, nil },
				Now:   func() time.Time { return now },
				Sleep: func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil },
			})
			if took := now.Sub(time.Unix(0, 0)); !errors.Is(err, gate.ErrRefused) || took != test.want {
				t.Errorf("Run = %v after %s, want refused after %s", err, took, test.want)
			}
		})
	}
}

func TestJudge(t *testing.T) {
	t.Parallel()
	in := gate.Input{Required: []probe.Target{required}, Prohibited: []probe.Target{prohibited}}
	if reasons, _ := gate.Judge(in, probe.Output{}); len(reasons) != 2 {
		t.Errorf("no result: %v", reasons)
	}
	if reasons, _ := gate.Judge(gate.Input{}, probe.Output{}); len(reasons) == 0 {
		t.Error("an input without targets is clean")
	}
}

func FuzzParseInput(f *testing.F) {
	f.Add([]byte(`{"timeout_ms":1,"must":["a"]}`))
	f.Add([]byte(`{"unknown":1}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		in, ok, err := gate.ParseInput(data)
		if ok != (err == nil) {
			t.Fatalf("ok %v with %v", ok, err)
		}
		if ok {
			gate.Judge(in, probe.Output{})
		}
	})
}
