package interactive

import (
	"fmt"

	"github.com/aurimasniekis/go-x/herdr/core"
)

// Phase is where a Claude Code session is in its life, derived from the
// OSC 7501 status it reports and from its terminal.
type Phase string

// The phases of a session.
const (
	// PhaseStarting: running, but it has not reported a status yet.
	PhaseStarting Phase = "starting"
	// PhaseIdle: waiting for input.
	PhaseIdle Phase = "idle"
	// PhaseWorking: a turn is running.
	PhaseWorking Phase = "working"
	// PhaseBackground: waiting for input, but a background task or
	// sub-agent (another status record) is still working.
	PhaseBackground Phase = "background"
	// PhaseDone: a turn ended and its result has not been seen yet; it
	// takes input like PhaseIdle.
	PhaseDone Phase = "done"
	// PhaseBlocked: waiting for a person (a permission, a question,
	// authentication). State.Kind says which, when it said.
	PhaseBlocked Phase = "blocked"
	// PhaseError: it reported an error.
	PhaseError Phase = "error"
	// PhaseFinished: the program ended.
	PhaseFinished Phase = "finished"
)

// State is what a session is doing at one moment. It is a plain value.
type State struct {
	// Phase is the phase.
	Phase Phase
	// Kind says what a PhaseBlocked session waits for, when it said.
	Kind core.BlockedKind
	// Turn is the terminal's turn counter.
	Turn uint64
}

// String returns the phase, with the blocked kind after a colon.
func (s State) String() string {
	if s.Kind != "" {
		return fmt.Sprintf("%s:%s", s.Phase, s.Kind)
	}
	return string(s.Phase)
}

// Classify derives a State from a terminal record: finished terminals are
// PhaseFinished, one that never reported is PhaseStarting, and otherwise the
// root status word decides. An idle or done root with another record still
// working is PhaseBackground, except for done, which stays PhaseDone. An
// unknown status word counts as PhaseStarting. Classify is pure.
func Classify(t core.Terminal) State {
	st := State{Turn: t.Turn}
	switch {
	case !t.Live():
		st.Phase = PhaseFinished
	case t.Status == nil:
		st.Phase = PhaseStarting
	default:
		switch t.Status.State {
		case core.StatusIdle:
			st.Phase = PhaseIdle
			for _, r := range t.Records {
				if r.State == core.StatusWorking {
					st.Phase = PhaseBackground
					break
				}
			}
		case core.StatusWorking:
			st.Phase = PhaseWorking
		case core.StatusDone:
			st.Phase = PhaseDone
		case core.StatusBlocked:
			st.Phase = PhaseBlocked
			st.Kind = t.Status.Kind
		case core.StatusError:
			st.Phase = PhaseError
		default:
			st.Phase = PhaseStarting
		}
	}
	return st
}

// Gate says in which states [Session.Send] may type.
type Gate int

// The gates. The zero value is GateIdle.
const (
	// GateIdle types only when the session takes a new message: idle, done
	// or idle with background work. Anything else is a *GateError.
	GateIdle Gate = iota
	// GateQueued also types while a turn runs; Claude Code queues the
	// message for after the turn.
	GateQueued
	// GateNone types whatever the state. herdr-core itself still refuses
	// a blocked program (core.KindBlocked).
	GateNone
)

// String returns the gate's name.
func (g Gate) String() string {
	switch g {
	case GateIdle:
		return "idle"
	case GateQueued:
		return "queued"
	case GateNone:
		return "none"
	}
	return fmt.Sprintf("gate(%d)", int(g))
}

// allows reports whether g lets a message in at s.
func (g Gate) allows(s State) bool {
	switch g { //nolint:exhaustive // GateIdle is the default path below
	case GateNone:
		return s.Phase != PhaseFinished
	case GateQueued:
		if s.Phase == PhaseWorking {
			return true
		}
	}
	return s.Phase == PhaseIdle || s.Phase == PhaseDone || s.Phase == PhaseBackground
}

// guard returns the status word herdr-core must still see when the text
// goes in, or "" when none can be demanded (a done session).
func guard(s State) core.StatusState {
	switch s.Phase { //nolint:exhaustive // only idle and working can be demanded of the core
	case PhaseIdle, PhaseBackground:
		return core.StatusIdle
	case PhaseWorking:
		return core.StatusWorking
	}
	return ""
}
