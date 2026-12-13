package interactive_test

import (
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
)

func TestAdopt(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	if got, want := r.sess.ID(), "11111111-2222-4333-8444-555555555555"; got != want {
		t.Errorf("ID = %q, want %q", got, want)
	}
	bare := r.fake.Add(core.Terminal{Name: "bare", Identity: "claude-code 2.1"})
	s, err := r.cl.Adopt(t.Context(), "bare")
	if err != nil || s.ID() != "" || s.Identity() != "claude-code 2.1" {
		t.Errorf("Adopt(bare) = %+v, %v", s, err)
	}
	if got := s.Transcript("/cfg"); got != "" {
		t.Errorf("Transcript without an ID = %q", got)
	}
	if _, err := r.cl.Adopt(t.Context(), "nope"); core.KindOf(err) != core.KindNotFound {
		t.Errorf("Adopt(nope) = %v, want not_found", err)
	}
	r.fake.Finish("bare", core.TerminalEnd{Reason: core.ReasonExited})
	if _, err := r.cl.Adopt(t.Context(), bare.Address); !errors.Is(err, interactive.ErrFinished) {
		t.Errorf("Adopt(finished) = %v, want ErrFinished", err)
	}
}

func TestList(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()))
	fake.Add(core.Terminal{Name: "a", Labels: map[string]string{"team": "x", interactive.LabelSession: "sid-a"}})
	fake.Add(core.Terminal{Name: "b", Labels: map[string]string{"team": "y"}})
	fake.Add(core.Terminal{Name: "c", Labels: map[string]string{"team": "x"}})
	fake.Finish("c", core.TerminalEnd{Reason: core.ReasonExited})

	all, err := cl.List(t.Context(), nil)
	if err != nil || len(all) != 2 {
		t.Fatalf("List(nil) = %d sessions, %v; want the 2 live ones", len(all), err)
	}
	some, err := cl.List(t.Context(), map[string]string{"team": "x"})
	if err != nil || len(some) != 1 || some[0].ID() != "sid-a" {
		t.Fatalf("List(team=x) = %v, %v", some, err)
	}
}

func TestTranscript(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	got := r.sess.Transcript("/cfg")
	want := "/cfg/projects/-work-project/11111111-2222-4333-8444-555555555555.jsonl"
	if got != want {
		t.Errorf("Transcript = %q, want %q", got, want)
	}
}

func TestSessionState(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	if st, err := r.sess.State(t.Context()); err != nil || st.Phase != interactive.PhaseStarting {
		t.Errorf("State = %v, %v; want starting", st, err)
	}
	r.status(core.StatusWorking)
	if st, _ := r.sess.State(t.Context()); st.Phase != interactive.PhaseWorking {
		t.Errorf("State = %v, want working", st)
	}
	r.fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonExited})
	if st, err := r.sess.State(t.Context()); err != nil || st.Phase != interactive.PhaseFinished {
		t.Errorf("State = %v, %v; want finished", st, err)
	}
}
