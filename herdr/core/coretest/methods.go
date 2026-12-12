package coretest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// handle answers one call.
func (c *Core) handle(ctx context.Context, cn *conn, m rpcIn) {
	c.mu.Lock()
	if q := c.fail[m.Method]; len(q) > 0 {
		e := q[0]
		c.fail[m.Method] = q[1:]
		c.mu.Unlock()
		cn.reply(m.ID, nil, e)
		return
	}
	c.mu.Unlock()
	if m.Method == "hello" || !c.offers(m.Method) {
		cn.reply(m.ID, nil, &core.Error{Code: -32601, Kind: core.KindUnknownMethod, Message: "unknown method " + m.Method})
		return
	}
	var (
		result any
		err    error
	)
	switch m.Method {
	case "terminal.run":
		result, err = c.run(ctx, m.Params)
	case "terminal.list":
		result, err = c.list(m.Params)
	case "terminal.get":
		result, err = c.get(m.Params)
	case "terminal.kill":
		result, err = c.kill(m.Params)
	case "terminal.rm":
		result, err = c.rm(m.Params)
	case "terminal.keep":
		result, err = c.keep(m.Params)
	case "terminal.label":
		result, err = c.label(m.Params)
	case "terminal.read":
		result, err = c.read(m.Params)
	case "terminal.attach":
		err = c.attach(cn, m)
	case "terminal.send":
		result, err = c.send(ctx, m.Params)
	case "terminal.wait":
		result, err = c.wait(ctx, m.Params)
	case "terminal.keys":
		result, err = c.keys(m.Params)
	case "terminal.interrupt":
		result, err = c.interrupt(m.Params)
	case "events.subscribe":
		err = c.subscribe(cn, m)
	}
	if !errors.Is(err, errReplied) {
		cn.reply(m.ID, result, err)
	}
}

// decode decodes params; a mismatch is invalid_params.
func decode[T any](raw json.RawMessage) (T, error) {
	var p T
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, &core.Error{Code: -32602, Kind: core.KindInvalidParams, Message: err.Error()}
	}
	return p, nil
}

func invalid(msg string) error { return &core.Error{Kind: core.KindInvalidParams, Message: msg} }

func finishedErr(tm *term) error {
	return &core.Error{Kind: core.KindFinished, Message: tm.t.Address + " has finished"}
}

// live finds a live terminal; c.mu must be held.
func (c *Core) live(name string) (*term, error) {
	tm := c.lookup(name)
	if tm == nil {
		return nil, notFound(name)
	}
	if !tm.t.Live() {
		return nil, finishedErr(tm)
	}
	return tm, nil
}

func word(tm *term) core.StatusState {
	if tm.t.Status == nil {
		return ""
	}
	return tm.t.Status.State
}

func duration(s *float64) time.Duration {
	if s == nil {
		return 0
	}
	return time.Duration(*s * float64(time.Second))
}

type target struct {
	Terminal string `json:"terminal"`
}

func (c *Core) run(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Argv     []string          `json:"argv"`
		Line     string            `json:"line"`
		Size     *core.Size        `json:"size"`
		Name     string            `json:"name"`
		Cwd      string            `json:"cwd"`
		On       string            `json:"on"`
		Labels   map[string]string `json:"labels"`
		Parent   string            `json:"parent"`
		NoParent bool              `json:"no_parent"`
		NoNotify bool              `json:"no_notify"`
		Remove   bool              `json:"rm"`
		Keep     bool              `json:"keep"`
		Wait     bool              `json:"wait"`
		Timeout  *float64          `json:"timeout"`
		Caller   string            `json:"caller"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if p.On != "" {
		return nil, &core.Error{Kind: core.KindMachineUnknown, Message: "no machine " + p.On}
	}
	argv := p.Argv
	if p.Line != "" {
		argv = []string{"sh", "-c", p.Line}
	}
	parent := p.Parent
	if parent == "" && !p.NoParent {
		parent = p.Caller
	}
	c.mu.Lock()
	if parent != "" {
		pt := c.lookup(parent)
		if pt == nil {
			c.mu.Unlock()
			return nil, notFound(parent)
		}
		parent = pt.t.Address
	}
	t := core.Terminal{
		Argv: argv, Name: p.Name, Cwd: p.Cwd, Labels: p.Labels, Parent: parent,
		Keep: p.Keep, Remove: p.Remove, Notify: parent != "" && !p.NoNotify,
	}
	if p.Size != nil {
		t.Cols, t.Rows = p.Size.Cols, p.Size.Rows
	}
	tm, e := c.add(t)
	if e != nil {
		c.mu.Unlock()
		return nil, e
	}
	rec, fn := tm.record(), c.onRun
	c.mu.Unlock()
	if fn != nil {
		fn(rec)
	}
	var res core.RunResult
	if p.Wait {
		w, err := c.await(ctx, tm, p.Timeout, c.statusCond(tm))
		if err != nil {
			return nil, err
		}
		res.Wait = &w
	}
	c.mu.Lock()
	res.Terminal = tm.record()
	if p.Wait {
		res.Output = tm.screen
	}
	c.mu.Unlock()
	return res, nil
}

func (c *Core) list(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		All    bool              `json:"all"`
		On     string            `json:"on"`
		Labels map[string]string `json:"labels"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if p.On != "" {
		return nil, &core.Error{Kind: core.KindMachineUnknown, Message: "no machine " + p.On}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	res := core.ListResult{Terminals: []core.Terminal{}, Machines: []core.MachineView{}}
	all := &subscription{labels: p.Labels}
	for _, tm := range c.terms {
		if !all.matches(&tm.t, tm.t.Labels) {
			continue
		}
		if !tm.t.Live() && !p.All {
			res.HiddenFinished++
			continue
		}
		res.Terminals = append(res.Terminals, tm.record())
	}
	return res, nil
}

func (c *Core) get(raw json.RawMessage) (any, error) {
	p, err := decode[target](raw)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.lookup(p.Terminal)
	if tm == nil {
		return nil, notFound(p.Terminal)
	}
	return tm.record(), nil
}

func (c *Core) kill(raw json.RawMessage) (any, error) {
	p, err := decode[target](raw)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.lookup(p.Terminal)
	if tm == nil {
		return nil, notFound(p.Terminal)
	}
	if tm.t.Live() {
		c.finish(tm, core.TerminalEnd{Reason: core.ReasonKilled})
	}
	return tm.record(), nil
}

func (c *Core) rm(raw json.RawMessage) (any, error) {
	p, err := decode[target](raw)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.lookup(p.Terminal)
	if tm == nil {
		return nil, notFound(p.Terminal)
	}
	if tm.t.Live() {
		return nil, &core.Error{Kind: core.KindLive, Message: tm.t.Address + " is live", Hint: "kill it first"}
	}
	c.remove(tm)
	c.notify()
	return map[string]string{"removed": tm.t.Address}, nil
}

func (c *Core) keep(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Terminal string `json:"terminal"`
		Keep     bool   `json:"keep"`
	}](raw)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.lookup(p.Terminal)
	if tm == nil {
		return nil, notFound(p.Terminal)
	}
	if !tm.t.Live() {
		return nil, invalid("only live terminals can be kept")
	}
	if tm.t.Keep != p.Keep {
		tm.t.Keep = p.Keep
		c.emit(tm, core.EventKeep, map[string]bool{"keep": p.Keep})
	}
	return tm.record(), nil
}

func (c *Core) label(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Terminal string            `json:"terminal"`
		Labels   map[string]string `json:"labels"`
	}](raw)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.lookup(p.Terminal)
	if tm == nil {
		return nil, notFound(p.Terminal)
	}
	c.setLabels(tm, p.Labels)
	return tm.record(), nil
}

func (c *Core) read(raw json.RawMessage) (any, error) {
	p, err := decode[target](raw)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tm := c.lookup(p.Terminal)
	if tm == nil {
		return nil, notFound(p.Terminal)
	}
	return core.Screen{Text: tm.screen, Complete: true, How: "screen"}, nil
}

func (c *Core) attach(cn *conn, m rpcIn) error {
	p, err := decode[struct {
		Terminal            string `json:"terminal"`
		Observe             bool   `json:"observe"`
		ResizeNotifications bool   `json:"resize_notifications"`
		Cols                int    `json:"cols"`
		Rows                int    `json:"rows"`
	}](m.Params)
	if err != nil {
		return err
	}
	if p.Cols < 1 || p.Cols > 0xffff || p.Rows < 1 || p.Rows > 0xffff {
		return invalid("size out of range")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tm, err := c.live(p.Terminal)
	if err != nil {
		return err
	}
	cn.nextCh++
	s := &outStream{
		conn: cn, id: cn.nextCh, credit: wire.Window, term: tm, observe: p.Observe,
		resizeNote: p.ResizeNotifications && c.supports("resize_notifications"),
	}
	if !p.Observe {
		c.resize(tm, core.Size{Cols: p.Cols, Rows: p.Rows}, s)
	}
	cn.reply(m.ID, map[string]any{
		"channel": s.id, "terminal": tm.record(), "resize_notifications": s.resizeNote,
		"automatic_input": c.supports("automatic_input"), "size_control": false,
	}, nil)
	cn.chans[s.id] = s
	tm.streams[s] = struct{}{}
	s.send(wire.Data, Paint(tm.screen))
	return errReplied
}

func (c *Core) subscribe(cn *conn, m rpcIn) error {
	p, err := decode[struct {
		Terminal   string            `json:"terminal"`
		ChildrenOf string            `json:"children_of"`
		Labels     map[string]string `json:"labels"`
		Docs       []string          `json:"docs"`
	}](m.Params)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	sub := &subscription{labels: p.Labels}
	for _, f := range []struct {
		name string
		set  *string
	}{{p.Terminal, &sub.terminal}, {p.ChildrenOf, &sub.childrenOf}} {
		if f.name == "" {
			continue
		}
		tm := c.lookup(f.name)
		if tm == nil {
			return notFound(f.name)
		}
		*f.set = tm.t.Address
	}
	sub.docsOnly = len(p.Docs) > 0 && p.Terminal == "" && p.ChildrenOf == "" && len(p.Labels) == 0
	cn.nextCh++
	s := &outStream{conn: cn, id: cn.nextCh, credit: wire.Window, sub: sub}
	cn.reply(m.ID, map[string]any{"seq": c.seq, "terminals": c.snapshot(sub), "channel": s.id}, nil)
	cn.chans[s.id] = s
	c.subs[s] = struct{}{}
	return errReplied
}

func (c *Core) send(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Terminal string           `json:"terminal"`
		Text     string           `json:"text"`
		Force    bool             `json:"force"`
		If       core.StatusState `json:"if"`
		Wait     bool             `json:"wait"`
		Timeout  *float64         `json:"timeout"`
	}](raw)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	tm, err := c.live(p.Terminal)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	w := word(tm)
	if p.If != "" && w != p.If {
		c.mu.Unlock()
		return nil, &core.Error{Kind: core.KindStatusMismatch, Message: "status is " + string(w) + ", not " + string(p.If)}
	}
	if w == core.StatusBlocked && !p.Force {
		c.mu.Unlock()
		return nil, &core.Error{Kind: core.KindBlocked, Message: tm.t.Address + " is blocked", Hint: "answer its dialog, or send with force"}
	}
	req := core.SendRequest{Terminal: p.Terminal, Text: p.Text, Force: p.Force, If: p.If, Wait: p.Wait, Timeout: duration(p.Timeout)}
	tm.sent = append(tm.sent, req)
	res := core.SendResult{Status: w, Turn: tm.t.Turn}
	fn := c.onInput
	c.mu.Unlock()
	if fn != nil {
		fn(Input{Terminal: tm.t.Address, Send: &req})
	}
	c.mu.Lock()
	started := tm.t.Turn > res.Turn || word(tm) == core.StatusWorking
	if tm.t.Reported {
		res.Started = &started
	}
	if p.Wait && tm.t.Reported && !started {
		res.Wait = new(c.waitResult(tm, true, core.WaitNotStarted))
	}
	c.mu.Unlock()
	if p.Wait && res.Wait == nil {
		turn := res.Turn
		w, err := c.await(ctx, tm, p.Timeout, func() (core.WaitResult, bool) {
			if !tm.t.Live() {
				return c.waitResult(tm, true, core.WaitExit), true
			}
			if tm.t.Turn > turn {
				return c.waitResult(tm, true, core.WaitStatus), true
			}
			return core.WaitResult{}, false
		})
		if err != nil {
			return nil, err
		}
		res.Wait = &w
	}
	return res, nil
}

func (c *Core) wait(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Terminal string        `json:"terminal"`
		Children core.Children `json:"children"`
		Output   string        `json:"output"`
		Timeout  *float64      `json:"timeout"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if p.Children != "" {
		return nil, invalid("coretest does not support waiting on children")
	}
	if p.Terminal == "" {
		return nil, &core.Error{Kind: core.KindNeedsTarget, Message: "give a terminal"}
	}
	c.mu.Lock()
	tm := c.lookup(p.Terminal)
	if tm == nil {
		c.mu.Unlock()
		return nil, notFound(p.Terminal)
	}
	from := len(tm.output)
	c.mu.Unlock()
	check := c.statusCond(tm)
	if p.Output != "" {
		check = func() (core.WaitResult, bool) {
			if !tm.t.Live() {
				return c.waitResult(tm, true, core.WaitExit), true
			}
			if strings.Contains(string(tm.output[from:]), p.Output) {
				return c.waitResult(tm, true, core.WaitOutput), true
			}
			return core.WaitResult{}, false
		}
	}
	return c.await(ctx, tm, p.Timeout, check)
}

// statusCond is terminal.wait's rule: the program is not working (a
// program that never reported is working until it exits).
func (c *Core) statusCond(tm *term) func() (core.WaitResult, bool) {
	return func() (core.WaitResult, bool) {
		if !tm.t.Live() {
			return c.waitResult(tm, true, core.WaitExit), true
		}
		if tm.t.Reported && word(tm) != core.StatusWorking {
			return c.waitResult(tm, true, core.WaitStatus), true
		}
		return core.WaitResult{}, false
	}
}

// waitResult describes a terminal at the end of a wait; c.mu must be
// held.
func (c *Core) waitResult(tm *term, ended bool, reason core.WaitReason) core.WaitResult {
	return core.WaitResult{
		Terminal: tm.t.Address, Ended: ended, Reason: reason, Status: word(tm), Turn: tm.t.Turn,
		ExitCode: tm.t.ExitCode, Signal: tm.t.Signal, Children: []core.WaitResult{},
	}
}

// await runs check under the lock each time the fake changes, until it
// reports a result, the timeout passes (a check-in, not an error) or ctx
// ends. Without a timeout it waits for as long as ctx lasts.
func (c *Core) await(ctx context.Context, tm *term, timeout *float64, check func() (core.WaitResult, bool)) (core.WaitResult, error) {
	var expired <-chan time.Time
	if d := duration(timeout); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		expired = t.C
	}
	for {
		c.mu.Lock()
		r, ok := check()
		changed := c.changed
		c.mu.Unlock()
		if ok {
			return r, nil
		}
		select {
		case <-changed:
		case <-expired:
			c.mu.Lock()
			r := c.waitResult(tm, false, core.WaitTimeout)
			c.mu.Unlock()
			return r, nil
		case <-ctx.Done():
			return core.WaitResult{}, &core.Error{Kind: core.KindCancelled, Message: "cancelled"} //nolint:misspell // the core's spelling
		}
	}
}

func (c *Core) keys(raw json.RawMessage) (any, error) {
	p, err := decode[struct {
		Terminal string   `json:"terminal"`
		Keys     []string `json:"keys"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(p.Keys) == 0 {
		return nil, invalid("no keys")
	}
	c.mu.Lock()
	tm, err := c.live(p.Terminal)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	tm.keys = append(tm.keys, slices.Clone(p.Keys))
	fn := c.onInput
	c.mu.Unlock()
	if fn != nil {
		fn(Input{Terminal: tm.t.Address, Keys: slices.Clone(p.Keys)})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return core.KeysResult{Status: word(tm), Turn: tm.t.Turn}, nil
}

func (c *Core) interrupt(raw json.RawMessage) (any, error) {
	p, err := decode[target](raw)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	tm, err := c.live(p.Terminal)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	key := "ctrl+c"
	if tm.t.Reported {
		key = "esc"
	}
	tm.interrupts++
	fn := c.onInput
	c.mu.Unlock()
	if fn != nil {
		fn(Input{Terminal: tm.t.Address, Keys: []string{key}, Interrupt: true})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	res := core.InterruptResult{Key: key}
	switch {
	case !tm.t.Live():
		res.Outcome = core.OutcomeExited
	case !tm.t.Reported:
		res.Outcome = core.OutcomeUnknown
	case word(tm) != core.StatusWorking:
		res.Outcome = core.OutcomeStopped
	default:
		res.Outcome = core.OutcomeStillWorking
	}
	return res, nil
}
