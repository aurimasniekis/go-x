package interactive

import (
	"context"
	"errors"
	"fmt"
	"path"
	"time"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/herdr/core"
)

// Session is one Claude Code program in a herdr-core terminal. It holds no
// mutable state: every method asks the core, so a Session is safe for
// concurrent use and stays valid as long as the terminal does. Create one
// with [Client.Start], [Client.Adopt] or [Client.List].
type Session struct {
	c    *Client
	id   string
	term core.Terminal
}

// ID returns the Claude Code session ID, empty for an adopted terminal that
// has no [LabelSession] label.
func (s *Session) ID() string { return s.id }

// Terminal returns the terminal as it was when the Session was created. Its
// Address is what to give core methods the Session does not wrap; use
// [Session.State] for what it does now.
func (s *Session) Terminal() core.Terminal { return s.term }

// Identity returns the terminal identity (TERM_PROGRAM and version) the
// program believes it runs in, fixed when the terminal started.
func (s *Session) Identity() string { return s.term.Identity }

// Transcript returns where Claude Code keeps this session's transcript under
// configDir (the session's CLAUDE_CONFIG_DIR): the project directory of the
// terminal's working directory, then the session ID, as claude/settings
// computes the project key. It returns "" when the session ID is unknown or is
// not a UUID (a label on an adopted terminal can say anything).
func (s *Session) Transcript(configDir string) string {
	if !validSessionID(s.id) {
		return ""
	}
	return path.Join(configDir, "projects", settings.ProjectKey(s.term.Cwd), s.id+".jsonl")
}

func (s *Session) addr() string { return s.term.Address }

// fetch returns the terminal as the core has it now.
func (s *Session) fetch(ctx context.Context) (*core.Terminal, error) {
	t, err := s.c.core.Get(ctx, s.addr())
	if err != nil {
		return nil, fmt.Errorf("interactive: %s: %w", s.addr(), err)
	}
	return t, nil
}

// State returns what the session is doing now.
//
// Errors: a *core.Error from the core (KindNotFound once the terminal was
// removed). A finished terminal is [PhaseFinished], not an error.
func (s *Session) State(ctx context.Context) (State, error) {
	t, err := s.fetch(ctx)
	if err != nil {
		return State{}, err
	}
	return Classify(*t), nil
}

// Send types text into the session and presses Enter, if the gate lets it.
// The gate is checked against the state the core reports, and the core
// repeats the check atomically for idle and working sessions, so a message is
// never typed over a turn that started a moment ago: it is retried once
// against the new state, then refused.
//
// Send returns the state the message went into, which is how to wait for its
// answer: the program has not reported "working" yet when Send returns, so
// [Session.Wait] would still see the old idle state. Pass the returned
// state's Turn to [Session.WaitTurn]:
//
//	sent, err := s.Send(ctx, "run the tests", interactive.GateIdle)
//	...
//	st, err := s.WaitTurn(ctx, sent.Turn, interactive.PhaseIdle)
//
// The returned Turn and phase are the ones the core reports for the moment the
// text went in, which can be later than the check when the core held the text
// back. A message sent into a working session ([GateQueued], or [GateNone])
// has Phase [PhaseWorking]: the turn that is running ends first and satisfies
// WaitTurn(sent.Turn), before the queued message runs, and Claude Code may
// also fold it into the running turn. Wait past the next turn (call WaitTurn
// again with the turn it returned) or watch the screen.
//
// On an error the returned state is the zero State.
//
// Errors: a *[GateError] (errors.Is ErrNotReady) when the gate refuses;
// [ErrFinished]; a *core.Error such as KindBlocked, or KindStatusMismatch when
// the session's status changed again after the one retry.
func (s *Session) Send(ctx context.Context, text string, g Gate) (State, error) {
	req := core.SendRequest{Terminal: s.addr(), Text: text}
	for attempt := 0; ; attempt++ {
		st, err := s.State(ctx)
		if err != nil {
			return State{}, err
		}
		if st.Phase == PhaseFinished {
			return State{}, ErrFinished
		}
		if g != GateNone {
			if !g.allows(st) {
				return State{}, &GateError{Gate: g, State: st}
			}
			req.If = guard(st)
		}
		res, err := s.send(ctx, req)
		if attempt == 0 && req.If != "" && core.KindOf(err) == core.KindStatusMismatch {
			continue
		}
		if err != nil {
			return State{}, err
		}
		return sentState(st, res), nil
	}
}

// sentState is the state the text went into: the checked state, with the turn
// and status the core reports for the moment the text went in (the core can
// hold the text back, and another turn may run meanwhile).
func sentState(st State, res *core.SendResult) State {
	if res == nil {
		return st
	}
	st.Turn = res.Turn
	if res.Status != "" {
		t := core.Terminal{Status: &core.Status{State: res.Status, Kind: st.Kind}, Turn: res.Turn}
		got := Classify(t)
		stillBackground := got.Phase == PhaseIdle && st.Phase == PhaseBackground
		if got.Phase != PhaseFinished && got.Phase != st.Phase && !stillBackground {
			st.Phase, st.Kind = got.Phase, got.Kind
		}
	}
	return st
}

func (s *Session) send(ctx context.Context, req core.SendRequest) (*core.SendResult, error) {
	res, err := s.c.core.Send(ctx, req)
	if err != nil {
		if core.KindOf(err) == core.KindFinished {
			return nil, fmt.Errorf("interactive: send: %w", errors.Join(ErrFinished, err))
		}
		return nil, fmt.Errorf("interactive: send: %w", err)
	}
	return res, nil
}

// Keys presses named keys ("enter", "esc", "down", "ctrl+c", ...), for
// answering dialogs and menus. There is no gate.
//
// Errors: [ErrFinished]; a *core.Error.
func (s *Session) Keys(ctx context.Context, keys ...string) error {
	if _, err := s.c.core.Keys(ctx, s.addr(), keys...); err != nil {
		if core.KindOf(err) == core.KindFinished {
			return fmt.Errorf("interactive: keys: %w", errors.Join(ErrFinished, err))
		}
		return fmt.Errorf("interactive: keys: %w", err)
	}
	return nil
}

// Interrupt presses the stop key and reports what the core observed. It never
// escalates; see [Session.Stop].
//
// Errors: [ErrFinished]; a *core.Error.
func (s *Session) Interrupt(ctx context.Context) (core.InterruptOutcome, error) {
	r, err := s.c.core.Interrupt(ctx, s.addr(), 0)
	if err != nil {
		if core.KindOf(err) == core.KindFinished {
			return "", fmt.Errorf("interactive: interrupt: %w", errors.Join(ErrFinished, err))
		}
		return "", fmt.Errorf("interactive: interrupt: %w", err)
	}
	return r.Outcome, nil
}

// Stop ends the session: it interrupts, waits up to grace for the program to
// exit, then kills it. When the core cannot deliver the interrupt (it fails
// with anything but a finished terminal), Stop kills at once instead of
// waiting. It returns how the program ended. A session that has
// finished already returns its end without doing anything.
//
// Errors: the context's error when ctx ends; a *core.Error.
func (s *Session) Stop(ctx context.Context, grace time.Duration) (core.TerminalEnd, error) {
	t, err := s.fetch(ctx)
	if err != nil {
		return core.TerminalEnd{}, err
	}
	if !t.Live() {
		return endOf(*t), nil
	}
	interrupted := true
	if _, err := s.Interrupt(ctx); err != nil {
		if ctx.Err() != nil {
			return core.TerminalEnd{}, fmt.Errorf("interactive: stop: %w", ctx.Err())
		}
		if !errors.Is(err, ErrFinished) {
			// Nothing was pressed, so there is nothing to wait for.
			interrupted = false
			s.c.log.Warn("interactive: stop: interrupt failed, killing", "terminal", s.addr(), "err", err)
		}
	}
	wctx, cancel := context.WithTimeout(ctx, grace)
	defer cancel()
	if !interrupted {
		cancel()
	}
	for ev, err := range s.Events(wctx) {
		if err != nil {
			break
		}
		if ev.Kind == EventFinished {
			if t, err := s.fetch(ctx); err == nil {
				return endOf(*t), nil
			}
			return *ev.End, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return core.TerminalEnd{}, fmt.Errorf("interactive: stop: %w", err)
	}
	k, err := s.c.core.Kill(ctx, s.addr())
	if err != nil {
		return core.TerminalEnd{}, fmt.Errorf("interactive: stop: %w", err)
	}
	return endOf(*k), nil
}

func endOf(t core.Terminal) core.TerminalEnd {
	return core.TerminalEnd{Reason: t.Reason, ExitCode: t.ExitCode, Signal: t.Signal, FinishedMS: t.FinishedMS}
}

// Screen returns the session's screen as text, with history lines of
// scrollback above it.
//
// Errors: a *core.Error.
func (s *Session) Screen(ctx context.Context, history int) (core.Screen, error) {
	r, err := s.c.core.Read(ctx, core.ReadRequest{Terminal: s.addr(), Lines: history})
	if err != nil {
		return core.Screen{}, fmt.Errorf("interactive: screen: %w", err)
	}
	return *r, nil
}
