package coretest

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// term is one terminal and what happened to it. Guarded by Core.mu.
type term struct {
	t          core.Terminal
	screen     string
	output     []byte
	sent       []core.SendRequest
	keys       [][]string
	resizes    []core.Size
	typed      []byte
	automatic  []byte
	interrupts int
	streams    map[*outStream]struct{}
}

// record returns a copy of the terminal's record that shares nothing
// with the fake.
func (tm *term) record() core.Terminal {
	t := tm.t
	t.Argv = slices.Clone(t.Argv)
	t.Labels = maps.Clone(t.Labels)
	t.Records = maps.Clone(t.Records)
	if t.Status != nil {
		s := *t.Status
		t.Status = &s
	}
	return t
}

// lookup finds a terminal by address, or a live one by name. c.mu must
// be held.
func (c *Core) lookup(name string) *term {
	for _, tm := range c.terms {
		if tm.t.Address == name {
			return tm
		}
	}
	for _, tm := range c.terms {
		if tm.t.Live() && tm.t.Name != "" && tm.t.Name == name {
			return tm
		}
	}
	return nil
}

func notFound(name string) *core.Error {
	return &core.Error{Kind: core.KindNotFound, Message: "no terminal " + name, Hint: "see hc ls --all"}
}

// find is lookup for the test's own calls: an unknown terminal fails the
// test. c.mu must be held.
func (c *Core) find(op, name string) *term {
	tm := c.lookup(name)
	if tm == nil {
		c.tb.Errorf("coretest: %s: no terminal %q", op, name)
	}
	return tm
}

var validName = regexp.MustCompile(`^[a-z0-9._-]{1,32}$`)

// add stores a new terminal and announces it. c.mu must be held.
func (c *Core) add(t core.Terminal) (*term, *core.Error) {
	if t.Name != "" {
		if !validName.MatchString(t.Name) {
			return nil, &core.Error{Kind: core.KindInvalidParams, Message: "invalid name " + strconv.Quote(t.Name), Hint: "use 1-32 of a-z 0-9 - _ ."}
		}
		if other := c.lookup(t.Name); other != nil && other.t.Live() {
			return nil, &core.Error{Kind: core.KindNameTaken, Message: "name " + t.Name + " is taken by " + other.t.Address}
		}
	}
	if t.Address == "" {
		c.next++
		t.Address = "t" + strconv.Itoa(c.next)
	} else if c.lookup(t.Address) != nil {
		return nil, &core.Error{Kind: core.KindInvalidParams, Message: "address " + t.Address + " is taken"}
	} else if n, err := strconv.Atoi(strings.TrimPrefix(t.Address, "t")); err == nil && n > c.next {
		c.next = n
	}
	if t.State == "" {
		t.State = core.StateLive
	}
	if t.Argv == nil {
		t.Argv = []string{"sh"}
	}
	t.Argv = slices.Clone(t.Argv)
	t.Labels = maps.Clone(t.Labels)
	if t.Labels == nil {
		t.Labels = map[string]string{}
	}
	t.Records = maps.Clone(t.Records)
	if t.Status != nil {
		s := *t.Status
		t.Status = &s
	}
	if t.Cwd == "" {
		t.Cwd = "/"
	}
	if t.Cols == 0 || t.Rows == 0 {
		t.Cols, t.Rows = 200, 120
	}
	if t.CreatedMS == 0 {
		t.CreatedMS = c.now().UnixMilli()
	}
	if t.Screen == "" {
		t.Screen = "exact"
	}
	if t.Live() && t.PID == nil {
		t.PID = new(1000 + c.next)
	}
	tm := &term{t: t, streams: map[*outStream]struct{}{}}
	c.terms = append(c.terms, tm)
	c.emit(tm, core.EventCreated, tm.record())
	c.notify()
	return tm, nil
}

// Add creates a terminal as if a program had started it, and returns its
// record. Empty fields get the defaults Run uses: the next free address
// ("t1", "t2", ...), state live, argv ["sh"], cwd "/", a 200x120 grid,
// the fake's clock and a pid. Subscribers hear created. An invalid or
// taken name or address fails the test.
func (c *Core) Add(t core.Terminal) core.Terminal {
	c.mu.Lock()
	defer c.mu.Unlock()
	tm, err := c.add(t)
	if err != nil {
		c.tb.Errorf("coretest: Add: %v", err)
		return core.Terminal{}
	}
	return tm.record()
}

// Terminal returns a copy of a terminal's record, by address or live
// name, and false when there is none.
func (c *Core) Terminal(name string) (core.Terminal, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.lookup(name)
	if tm == nil {
		return core.Terminal{}, false
	}
	return tm.record(), true
}

// SetStatus sets a terminal's root OSC 7501 record, as if its program had
// reported it, and marks it as reporting. Subscribers hear status; when
// the word leaves working, the turn counter goes up and they hear turn
// too. Waits that were waiting for it end. An unknown terminal fails the
// test.
func (c *Core) SetStatus(name string, s core.Status) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.find("SetStatus", name)
	if tm == nil {
		return
	}
	old := tm.t.Status
	if old == nil || old.State != s.State || tm.t.StatusMS == nil {
		tm.t.StatusMS = new(c.now().UnixMilli())
	}
	tm.t.Status = &s
	tm.t.Reported = true
	c.emitStatus(tm)
	if old != nil && old.State == core.StatusWorking && s.State != core.StatusWorking {
		tm.t.Turn++
		c.emit(tm, core.EventTurn, core.TurnChange{Turn: tm.t.Turn, State: s.State})
	}
	c.notify()
}

// SetRecord sets (or, with nil, removes) one of a terminal's other OSC
// 7501 records by id. Subscribers hear status. An unknown terminal fails
// the test.
func (c *Core) SetRecord(name, id string, s *core.Status) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.find("SetRecord", name)
	if tm == nil {
		return
	}
	if s == nil {
		delete(tm.t.Records, id)
	} else {
		if tm.t.Records == nil {
			tm.t.Records = map[string]core.Status{}
		}
		tm.t.Records[id] = *s
	}
	tm.t.Reported = true
	c.emitStatus(tm)
	c.notify()
}

func (c *Core) emitStatus(tm *term) {
	r := tm.record()
	c.emit(tm, core.EventStatus, core.StatusChange{Status: r.Status, Records: r.Records, Reported: true, StatusMS: r.StatusMS})
}

// SetScreen sets the text that Read returns for a terminal and that the
// fake paints on attach (see [Paint]). It does not send anything to
// attached viewers; use [Core.Output] or [Core.Repaint] for that. An
// unknown terminal fails the test.
func (c *Core) SetScreen(name, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tm := c.find("SetScreen", name); tm != nil {
		tm.screen = text
	}
}

// SetTitle sets a terminal's window title. Subscribers hear title. An
// unknown terminal fails the test.
func (c *Core) SetTitle(name, title string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tm := c.find("SetTitle", name); tm != nil {
		tm.t.Title = title
		c.emit(tm, core.EventTitle, map[string]string{"title": title})
	}
}

// Output sends program output to every attached viewer, in order and
// with flow control: a viewer more than the lag limit behind gets a fresh
// paint instead of the backlog. Waits for this output (WaitRequest.Output)
// end. It does not change the screen that Read returns; call
// [Core.SetScreen] for that. An unknown terminal fails the test.
func (c *Core) Output(name string, b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.find("Output", name)
	if tm == nil {
		return
	}
	tm.output = append(tm.output, b...)
	for s := range tm.streams {
		s.send(wire.Data, slices.Clone(b))
	}
	c.notify()
}

// Repaint drops what every viewer of a terminal has not received yet and
// sends each a fresh paint of the screen, as herdr-core does for a viewer
// that fell too far behind: a viewer that negotiated resize
// notifications gets RESIZE first. An unknown terminal fails the test.
func (c *Core) Repaint(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.find("Repaint", name)
	if tm == nil {
		return
	}
	for s := range tm.streams {
		if !s.done {
			s.catchUp()
		}
	}
}

// Finish ends a terminal's program for good with end's reason, exit code
// and signal (FinishedMS defaults to the fake's clock). Its status is
// cleared, subscribers hear finished, attach streams end after what they
// have queued, with end's reason, and waits end. A terminal run with
// Remove is removed right after. Finishing an unknown or finished
// terminal fails the test.
func (c *Core) Finish(name string, end core.TerminalEnd) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.find("Finish", name)
	if tm == nil {
		return
	}
	if !tm.t.Live() {
		c.tb.Errorf("coretest: Finish: %s already finished", tm.t.Address)
		return
	}
	c.finish(tm, end)
}

// finish ends a live terminal. c.mu must be held.
func (c *Core) finish(tm *term, end core.TerminalEnd) {
	if end.Reason == "" {
		end.Reason = core.ReasonExited
	}
	if end.FinishedMS == nil {
		end.FinishedMS = new(c.now().UnixMilli())
	}
	tm.t.State = core.StateFinished
	tm.t.Reason, tm.t.ExitCode, tm.t.Signal, tm.t.FinishedMS = end.Reason, end.ExitCode, end.Signal, end.FinishedMS
	tm.t.PID, tm.t.Status, tm.t.Foreground = nil, nil, nil
	c.emit(tm, core.EventFinished, end)
	for s := range tm.streams {
		s.end(core.StreamEnd{Reason: end.Reason, ExitCode: end.ExitCode, Signal: end.Signal})
	}
	if tm.t.Remove {
		c.remove(tm)
	}
	c.notify()
}

// remove forgets a finished terminal. c.mu must be held.
func (c *Core) remove(tm *term) {
	c.emit(tm, core.EventRemoved, nil)
	c.terms = slices.DeleteFunc(c.terms, func(o *term) bool { return o == tm })
}

// Sent returns the Send calls made to a terminal, in order, with Terminal
// as the caller named it. An unknown terminal returns nil.
func (c *Core) Sent(name string) []core.SendRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tm := c.lookup(name); tm != nil {
		return slices.Clone(tm.sent)
	}
	return nil
}

// Keys returns the keys of each Keys call made to a terminal, in order.
// Interrupts are counted by [Core.Interrupts] instead. An unknown terminal
// returns nil.
func (c *Core) Keys(name string) [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tm := c.lookup(name); tm != nil {
		out := make([][]string, len(tm.keys))
		for i, k := range tm.keys {
			out[i] = slices.Clone(k)
		}
		return out
	}
	return nil
}

// Interrupts returns how many times a terminal was interrupted.
func (c *Core) Interrupts(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tm := c.lookup(name); tm != nil {
		return tm.interrupts
	}
	return 0
}

// Resizes returns the sizes viewers asked for with Stream.Resize, in
// order. An unknown terminal returns nil.
func (c *Core) Resizes(name string) []core.Size {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tm := c.lookup(name); tm != nil {
		return slices.Clone(tm.resizes)
	}
	return nil
}

// Typed returns the bytes viewers wrote to a terminal's attach streams
// with Stream.Write; automatic is what they sent with
// Stream.WriteAutomatic. Observers' input is ignored, as by herdr-core.
func (c *Core) Typed(name string) (typed, automatic []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tm := c.lookup(name); tm != nil {
		return slices.Clone(tm.typed), slices.Clone(tm.automatic)
	}
	return nil, nil
}
