package coretest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
)

func idle() core.Status    { return core.Status{State: core.StatusIdle} }
func working() core.Status { return core.Status{State: core.StatusWorking} }

// turn makes every Send a turn: working, then idle.
func turn(fake *coretest.Core) func(coretest.Input) {
	return func(in coretest.Input) {
		if in.Send != nil {
			fake.SetStatus(in.Terminal, working())
			fake.SetStatus(in.Terminal, idle())
		}
	}
}

func TestHello(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		opts        []coretest.Option
		version     string
		attach      bool
		sizeNotices bool
		unsupported string
	}{
		{name: "defaults", version: coretest.Version, attach: true, sizeNotices: true},
		{
			name:    "older core",
			opts:    []coretest.Option{coretest.WithVersion("0.1.17"), coretest.WithFeatures("framed", "attach"), coretest.WithoutMethods("terminal.interrupt")},
			version: "0.1.17", attach: true, unsupported: "terminal.interrupt",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := coretest.New(t, tt.opts...)
			c := fake.Client(t.Context())
			h := c.Hello()
			if h.Version != tt.version || h.Generation != core.Generation {
				t.Fatalf("hello %+v", h)
			}
			if c.Supports("attach") != tt.attach || c.Supports("resize_notifications") != tt.sizeNotices || c.Supports("size_control") {
				t.Fatalf("features %v", h.Features)
			}
			for _, m := range coretest.Methods() {
				if want := m != tt.unsupported; c.HasMethod(m) != want {
					t.Errorf("HasMethod(%s) = %v", m, !want)
				}
			}
			term := fake.Add(core.Terminal{})
			if tt.unsupported != "" {
				if _, err := c.Interrupt(t.Context(), term.Address, 0); !errors.Is(err, core.ErrUnsupported) {
					t.Fatalf("Interrupt: %v", err)
				}
				var r any
				if err := c.Call(t.Context(), tt.unsupported, map[string]string{"terminal": term.Address}, &r); core.KindOf(err) != core.KindUnknownMethod {
					t.Fatalf("Call: %v", err)
				}
			}
			s, err := c.Attach(t.Context(), core.AttachRequest{Terminal: term.Address, Cols: 80, Rows: 24, Observe: true, ResizeNotifications: true})
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Negotiated(); got.ResizeNotifications != tt.sizeNotices || got.AutomaticInput != tt.sizeNotices || got.SizeControl {
				t.Fatalf("negotiated %+v", got)
			}
		})
	}
}

func TestUnknownMethod(t *testing.T) {
	t.Parallel()
	c := coretest.New(t).Client(t.Context())
	if err := c.Call(t.Context(), "doc.get", map[string]string{"name": "x"}, nil); core.KindOf(err) != core.KindUnknownMethod {
		t.Fatalf("doc.get: %v", err)
	}
	if _, err := c.ServerStatus(t.Context()); !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("ServerStatus: %v", err)
	}
}

func TestTerminalLifecycle(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t, coretest.WithClock(func() time.Time { return time.UnixMilli(5000) }))
	c := fake.Client(t.Context(), core.WithCaller("t1"))
	ctx := t.Context()
	parent := fake.Add(core.Terminal{Name: "lead"})
	if parent.Address != "t1" || !parent.Live() || parent.Cols != 200 || parent.Rows != 120 || parent.CreatedMS != 5000 || parent.PID == nil {
		t.Fatalf("Add %+v", parent)
	}
	run, err := c.Run(ctx, core.RunRequest{
		Line: "make test", Name: "build", Labels: map[string]string{"role": "build"}, Size: &core.Size{Cols: 80, Rows: 24}, Keep: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := run.Terminal
	if r.Address != "t2" || r.Parent != "t1" || !r.Notify || !r.Keep || r.Cols != 80 || !slices.Equal(r.Argv, []string{"sh", "-c", "make test"}) {
		t.Fatalf("Run %+v", r)
	}
	if got, err := c.Get(ctx, "build"); err != nil || got.Address != "t2" {
		t.Fatalf("Get by name: %+v %v", got, err)
	}
	if got, err := c.Label(ctx, "t2", map[string]string{"role": "", "team": "a"}); err != nil || len(got.Labels) != 1 || got.Labels["team"] != "a" {
		t.Fatalf("Label: %+v %v", got, err)
	}
	if got, err := c.Keep(ctx, "t2", false); err != nil || got.Keep {
		t.Fatalf("Keep: %+v %v", got, err)
	}
	if err := c.Remove(ctx, "t2"); core.KindOf(err) != core.KindLive {
		t.Fatalf("Remove live: %v", err)
	}
	killed, err := c.Kill(ctx, "t2")
	if err != nil || killed.Live() || killed.Reason != core.ReasonKilled || killed.FinishedMS == nil || *killed.FinishedMS != 5000 {
		t.Fatalf("Kill: %+v %v", killed, err)
	}
	if _, err := c.Kill(ctx, "t2"); err != nil {
		t.Fatalf("Kill again: %v", err)
	}
	if _, err := c.Keep(ctx, "t2", true); core.KindOf(err) != core.KindInvalidParams {
		t.Fatalf("Keep finished: %v", err)
	}
	list, err := c.List(ctx, core.ListRequest{})
	if err != nil || len(list.Terminals) != 1 || list.HiddenFinished != 1 || list.Machines == nil {
		t.Fatalf("List: %+v %v", list, err)
	}
	list, err = c.List(ctx, core.ListRequest{All: true, Labels: map[string]string{"team": "a"}})
	if err != nil || len(list.Terminals) != 1 || list.Terminals[0].Address != "t2" {
		t.Fatalf("List all: %+v %v", list, err)
	}
	if err := c.Remove(ctx, "t2"); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.Terminal("t2"); ok {
		t.Fatal("t2 still there")
	}
	if _, err := c.Run(ctx, core.RunRequest{Name: "lead"}); core.KindOf(err) != core.KindNameTaken {
		t.Fatalf("name taken: %v", err)
	}
	// A finished terminal's name is free again.
	if _, err := c.Run(ctx, core.RunRequest{Name: "build", Remove: true, NoParent: true}); err != nil {
		t.Fatal(err)
	}
	fake.Finish("build", core.TerminalEnd{ExitCode: new(0)})
	if _, ok := fake.Terminal("t3"); ok {
		t.Fatal("rm terminal kept")
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	ctx := t.Context()
	done := fake.Add(core.Terminal{State: core.StateFinished})
	tests := []struct {
		name string
		call func() error
		want core.ErrorKind
	}{
		{"get unknown", func() error { _, err := c.Get(ctx, "t9"); return err }, core.KindNotFound},
		{"read unknown", func() error { _, err := c.Read(ctx, core.ReadRequest{Terminal: "x"}); return err }, core.KindNotFound},
		{"kill unknown", func() error { _, err := c.Kill(ctx, "x"); return err }, core.KindNotFound},
		{"rm unknown", func() error { return c.Remove(ctx, "x") }, core.KindNotFound},
		{"keep unknown", func() error { _, err := c.Keep(ctx, "x", true); return err }, core.KindNotFound},
		{"label unknown", func() error { _, err := c.Label(ctx, "x", nil); return err }, core.KindNotFound},
		{"run invalid name", func() error { _, err := c.Run(ctx, core.RunRequest{Name: "Not Valid"}); return err }, core.KindInvalidParams},
		{"run on machine", func() error { _, err := c.Run(ctx, core.RunRequest{On: "far"}); return err }, core.KindMachineUnknown},
		{"run unknown parent", func() error { _, err := c.Run(ctx, core.RunRequest{Parent: "x"}); return err }, core.KindNotFound},
		{"list on machine", func() error { _, err := c.List(ctx, core.ListRequest{On: "far"}); return err }, core.KindMachineUnknown},
		{"send finished", func() error { _, err := c.Send(ctx, core.SendRequest{Terminal: done.Address}); return err }, core.KindFinished},
		{"send unknown", func() error { _, err := c.Send(ctx, core.SendRequest{Terminal: "x"}); return err }, core.KindNotFound},
		{"keys finished", func() error { _, err := c.Keys(ctx, done.Address, "a"); return err }, core.KindFinished},
		{"interrupt finished", func() error { _, err := c.Interrupt(ctx, done.Address, 0); return err }, core.KindFinished},
		{"attach finished", func() error {
			_, err := c.Attach(ctx, core.AttachRequest{Terminal: done.Address, Cols: 1, Rows: 1})
			return err
		}, core.KindFinished},
		{"subscribe unknown", func() error { _, err := c.Subscribe(ctx, core.SubscribeRequest{ChildrenOf: "x"}); return err }, core.KindNotFound},
		{"wait unknown", func() error { _, err := c.Wait(ctx, core.WaitRequest{Terminal: "x"}); return err }, core.KindNotFound},
		{"wait children", func() error { _, err := c.Wait(ctx, core.WaitRequest{Children: core.ChildrenAll}); return err }, core.KindInvalidParams},
		{"wait no target", func() error { _, err := c.Wait(ctx, core.WaitRequest{}); return err }, core.KindNeedsTarget},
		{"bad params", func() error { return c.Call(ctx, "terminal.get", map[string]int{"terminal": 1}, nil) }, core.KindInvalidParams},
		{"keys none", func() error {
			return c.Call(ctx, "terminal.keys", map[string]any{"terminal": "t1", "keys": []string{}}, nil)
		}, core.KindInvalidParams},
		{"attach size", func() error {
			return c.Call(ctx, "terminal.attach", map[string]any{"terminal": "t1", "cols": 0, "rows": 1}, nil)
		}, core.KindInvalidParams},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := tt.call(); core.KindOf(err) != tt.want {
				t.Fatalf("got %v, want %s", err, tt.want)
			}
		})
	}
}

func TestFailNext(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	term := fake.Add(core.Terminal{})
	fake.FailNext("terminal.get", core.Error{Kind: core.KindUnavailable, Message: "busy", Hint: "retry"})
	_, err := c.Get(t.Context(), term.Address)
	if e, ok := errors.AsType[*core.Error](err); !ok || e.Kind != core.KindUnavailable || e.Hint != "retry" || e.Code != -32000 {
		t.Fatalf("first: %v", err)
	}
	if _, err := c.Get(t.Context(), term.Address); err != nil {
		t.Fatalf("second: %v", err)
	}
}

func TestSend(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		status    *core.Status
		onInput   bool
		req       core.SendRequest
		wantKind  core.ErrorKind
		wantStart *bool
		wantWait  core.WaitReason
		wantTurn  uint64
	}{
		{name: "never reported", req: core.SendRequest{Text: "ls"}},
		{name: "turn", status: new(idle()), onInput: true, req: core.SendRequest{Text: "hi"}, wantStart: new(true)},
		{name: "turn waited", status: new(idle()), onInput: true, req: core.SendRequest{Text: "hi", Wait: true}, wantStart: new(true), wantWait: core.WaitStatus, wantTurn: 1},
		{name: "not started", status: new(idle()), req: core.SendRequest{Text: "hi", Wait: true}, wantStart: new(false), wantWait: core.WaitNotStarted},
		{name: "blocked", status: &core.Status{State: core.StatusBlocked}, req: core.SendRequest{Text: "y"}, wantKind: core.KindBlocked},
		{name: "blocked forced", status: &core.Status{State: core.StatusBlocked}, req: core.SendRequest{Text: "y", Force: true}, wantStart: new(false)},
		{name: "if mismatch", status: new(working()), req: core.SendRequest{Text: "y", If: core.StatusIdle}, wantKind: core.KindStatusMismatch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := coretest.New(t)
			c := fake.Client(t.Context())
			term := fake.Add(core.Terminal{Name: "agent"})
			if tt.status != nil {
				fake.SetStatus("agent", *tt.status)
			}
			var inputs []coretest.Input
			fake.OnInput(func(in coretest.Input) {
				inputs = append(inputs, in)
				if tt.onInput {
					turn(fake)(in)
				}
			})
			tt.req.Terminal = "agent"
			res, err := c.Send(t.Context(), tt.req)
			if core.KindOf(err) != tt.wantKind {
				t.Fatalf("err %v, want %q", err, tt.wantKind)
			}
			if err != nil {
				if len(fake.Sent("agent")) != 0 {
					t.Fatal("refused send recorded")
				}
				return
			}
			if (res.Started == nil) != (tt.wantStart == nil) || (res.Started != nil && *res.Started != *tt.wantStart) {
				t.Fatalf("Started %v, want %v", res.Started, tt.wantStart)
			}
			if tt.wantWait == "" && res.Wait != nil || tt.wantWait != "" && (res.Wait == nil || res.Wait.Reason != tt.wantWait || res.Wait.Turn != tt.wantTurn) {
				t.Fatalf("Wait %+v, want %s", res.Wait, tt.wantWait)
			}
			sent := fake.Sent(term.Address)
			if len(sent) != 1 || sent[0] != tt.req || len(inputs) != 1 || inputs[0].Send == nil || inputs[0].Terminal != term.Address {
				t.Fatalf("sent %+v, inputs %+v", sent, inputs)
			}
		})
	}
}

func TestSendWaitsForTurn(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	term := fake.Add(core.Terminal{})
	fake.SetStatus(term.Address, idle())
	sent := make(chan struct{}, 2)
	fake.OnInput(func(in coretest.Input) {
		fake.SetStatus(in.Terminal, working())
		sent <- struct{}{}
	})
	type result struct {
		res *core.SendResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := c.Send(t.Context(), core.SendRequest{Terminal: term.Address, Text: "go", Wait: true})
		done <- result{res, err}
	}()
	<-sent
	fake.SetStatus(term.Address, core.Status{State: core.StatusDone})
	got := <-done
	if got.err != nil || got.res.Status != core.StatusIdle || got.res.Turn != 0 || got.res.Wait.Turn != 1 || got.res.Wait.Status != core.StatusDone {
		t.Fatalf("%+v %v", got.res, got.err)
	}
	// A program that exits ends the wait too.
	go func() {
		res, err := c.Send(t.Context(), core.SendRequest{Terminal: term.Address, Text: "quit", Wait: true})
		done <- result{res, err}
	}()
	<-sent
	fake.Finish(term.Address, core.TerminalEnd{ExitCode: new(3)})
	got = <-done
	if got.err != nil || got.res.Wait.Reason != core.WaitExit || *got.res.Wait.ExitCode != 3 {
		t.Fatalf("%+v %v", got.res, got.err)
	}
}

func TestWait(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		req    core.WaitRequest
		status *core.Status
		act    func(fake *coretest.Core, addr string)
		want   core.WaitReason
		ended  bool
	}{
		{name: "already idle", status: new(idle()), want: core.WaitStatus, ended: true},
		{name: "leaves working", status: new(working()), act: func(f *coretest.Core, a string) { f.SetStatus(a, idle()) }, want: core.WaitStatus, ended: true},
		{name: "never reported until exit", act: func(f *coretest.Core, a string) { f.Finish(a, core.TerminalEnd{}) }, want: core.WaitExit, ended: true},
		{name: "output until exit", req: core.WaitRequest{Output: "x"}, act: func(f *coretest.Core, a string) { f.Finish(a, core.TerminalEnd{}) }, want: core.WaitExit, ended: true},
		{name: "timeout", status: new(working()), req: core.WaitRequest{Timeout: time.Millisecond}, want: core.WaitTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := coretest.New(t)
			c := fake.Client(t.Context())
			term := fake.Add(core.Terminal{})
			fake.Output(term.Address, []byte("ready before the wait"))
			if tt.status != nil {
				fake.SetStatus(term.Address, *tt.status)
			}
			tt.req.Terminal = term.Address
			done := make(chan *core.WaitResult, 1)
			go func() {
				res, err := c.Wait(t.Context(), tt.req)
				if err != nil {
					t.Error(err)
				}
				done <- res
			}()
			if tt.act != nil {
				waitForWaiter(t, c, term.Address)
				tt.act(fake, term.Address)
			}
			res := <-done
			if res == nil || res.Reason != tt.want || res.Ended != tt.ended || res.Terminal != term.Address || res.Children == nil {
				t.Fatalf("got %+v, want %s", res, tt.want)
			}
		})
	}
}

// waitForWaiter gives a wait time to start: a round trip on the same
// connection is answered after the wait's request was read.
func waitForWaiter(t *testing.T, c *core.Client, addr string) {
	t.Helper()
	for range 3 {
		if _, err := c.Get(t.Context(), addr); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWaitOutput(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	term := fake.Add(core.Terminal{})
	fake.Output(term.Address, []byte("ready before the wait"))
	done := make(chan *core.WaitResult, 1)
	go func() {
		res, err := c.Wait(t.Context(), core.WaitRequest{Terminal: term.Address, Output: "ready"})
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	// Output from before the wait does not count. The wait may start at
	// any moment, so keep printing until it sees some.
	for {
		select {
		case res := <-done:
			if res == nil || res.Reason != core.WaitOutput || !res.Ended {
				t.Fatalf("got %+v", res)
			}
			return
		default:
			fake.Output(term.Address, []byte(" ready"))
			waitForWaiter(t, c, term.Address)
		}
	}
}

func TestWaitCancel(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	term := fake.Add(core.Terminal{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := c.Wait(ctx, core.WaitRequest{Terminal: term.Address})
		done <- err
	}()
	waitForWaiter(t, c, term.Address)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("wait: %v", err)
	}
	// The connection still works.
	if _, err := c.Get(t.Context(), term.Address); err != nil {
		t.Fatal(err)
	}
}

func TestRunWait(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	var started []core.Terminal
	fake.OnRun(func(term core.Terminal) {
		started = append(started, term)
		fake.SetScreen(term.Address, "$ ok")
		fake.SetStatus(term.Address, idle())
	})
	res, err := c.Run(t.Context(), core.RunRequest{Argv: []string{"agent"}, Wait: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(started) != 1 || res.Output != "$ ok" || res.Wait == nil || res.Wait.Reason != core.WaitStatus || res.Status == nil {
		t.Fatalf("%+v %+v", res, started)
	}
}

func TestKeysAndInterrupt(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	ctx := t.Context()
	shell := fake.Add(core.Terminal{})
	agent := fake.Add(core.Terminal{})
	fake.SetStatus(agent.Address, working())
	var inputs []coretest.Input
	stop := false
	fake.OnInput(func(in coretest.Input) {
		inputs = append(inputs, in)
		if in.Interrupt && stop {
			fake.SetStatus(in.Terminal, idle())
		}
	})
	if res, err := c.Keys(ctx, agent.Address, "down", "enter"); err != nil || res.Status != core.StatusWorking {
		t.Fatalf("Keys: %+v %v", res, err)
	}
	tests := []struct {
		term    string
		stop    bool
		key     string
		outcome core.InterruptOutcome
	}{
		{shell.Address, false, "ctrl+c", core.OutcomeUnknown},
		{agent.Address, false, "esc", core.OutcomeStillWorking},
		{agent.Address, true, "esc", core.OutcomeStopped},
	}
	for _, tt := range tests {
		stop = tt.stop
		res, err := c.Interrupt(ctx, tt.term, 0)
		if err != nil || res.Key != tt.key || res.Outcome != tt.outcome {
			t.Fatalf("Interrupt %s: %+v %v", tt.term, res, err)
		}
	}
	fake.OnInput(func(in coretest.Input) { fake.Finish(in.Terminal, core.TerminalEnd{}) })
	if res, err := c.Interrupt(ctx, shell.Address, 0); err != nil || res.Outcome != core.OutcomeExited {
		t.Fatalf("Interrupt exit: %+v %v", res, err)
	}
	if got := fake.Keys(agent.Address); len(got) != 1 || !slices.Equal(got[0], []string{"down", "enter"}) {
		t.Fatalf("Keys %v", got)
	}
	if fake.Interrupts(agent.Address) != 2 || fake.Interrupts(shell.Address) != 2 {
		t.Fatal("interrupts not counted")
	}
	if len(inputs) != 4 || !inputs[1].Interrupt || !slices.Equal(inputs[0].Keys, []string{"down", "enter"}) {
		t.Fatalf("inputs %+v", inputs)
	}
}

func readOutput(t *testing.T, s *core.Stream, n int) ([]core.Chunk, []byte) {
	t.Helper()
	var chunks []core.Chunk
	var out []byte
	for len(out) < n {
		ch, err := s.Next(t.Context())
		if err != nil {
			t.Fatalf("Next after %d of %d bytes: %v", len(out), n, err)
		}
		chunks = append(chunks, ch)
		out = append(out, ch.Data...)
	}
	return chunks, out
}

func TestAttach(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	term := fake.Add(core.Terminal{Name: "app"})
	fake.SetScreen("app", "line 1\nline 2")
	var inputs []coretest.Input
	var mu sync.Mutex
	fake.OnInput(func(in coretest.Input) {
		mu.Lock()
		inputs = append(inputs, in)
		mu.Unlock()
	})
	s, err := c.Attach(t.Context(), core.AttachRequest{Terminal: "app", Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	if s.Terminal().Cols != 100 || s.Terminal().Rows != 30 {
		t.Fatalf("active attach did not claim the grid: %+v", s.Terminal())
	}
	paint := coretest.Paint("line 1\nline 2")
	if string(paint) != "\x1b[H\x1b[2Jline 1\r\nline 2" {
		t.Fatalf("Paint %q", paint)
	}
	chunks, got := readOutput(t, s, len(paint))
	if !bytes.Equal(got, paint) || !chunks[0].Repaint {
		t.Fatalf("first paint %q %+v", got, chunks)
	}
	fake.Output("app", []byte("hello"))
	if chunks, got = readOutput(t, s, 5); string(got) != "hello" || chunks[0].Repaint {
		t.Fatalf("output %q %+v", got, chunks)
	}
	if _, err := s.Write([]byte("ls\r")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteAutomatic([]byte("\x1b[1;1R")); err != nil {
		t.Fatal(err)
	}
	if err := s.Resize(120, 40); err != nil {
		t.Fatal(err)
	}
	if err := s.Focus(true); err != nil {
		t.Fatal(err)
	}
	waitForWaiter(t, c, term.Address) // the stream frames are handled in order before this answer
	typed, auto := fake.Typed("app")
	if string(typed) != "ls\r" || string(auto) != "\x1b[1;1R" {
		t.Fatalf("typed %q auto %q", typed, auto)
	}
	if got := fake.Resizes("app"); !slices.Equal(got, []core.Size{{Cols: 120, Rows: 40}}) {
		t.Fatalf("resizes %v", got)
	}
	if rec, _ := fake.Terminal("app"); rec.Cols != 120 || rec.Rows != 40 {
		t.Fatalf("grid %dx%d", rec.Cols, rec.Rows)
	}
	mu.Lock()
	if len(inputs) != 2 || string(inputs[0].Data) != "ls\r" || !inputs[1].Automatic {
		t.Fatalf("inputs %+v", inputs)
	}
	mu.Unlock()
	fake.Output("app", []byte("bye"))
	fake.Finish("app", core.TerminalEnd{ExitCode: new(0)})
	if _, got = readOutput(t, s, 3); string(got) != "bye" {
		t.Fatalf("last output %q", got)
	}
	if _, err := s.Next(t.Context()); !errors.Is(err, io.EOF) {
		t.Fatalf("end: %v", err)
	}
	if end, ok := s.End(); !ok || end.Reason != core.ReasonExited || end.ExitCode == nil || *end.ExitCode != 0 {
		t.Fatalf("End %+v %v", end, ok)
	}
}

func TestAttachObserver(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	term := fake.Add(core.Terminal{Cols: 80, Rows: 24})
	obs, err := c.Attach(t.Context(), core.AttachRequest{Terminal: term.Address, Cols: 10, Rows: 10, Observe: true, ResizeNotifications: true})
	if err != nil {
		t.Fatal(err)
	}
	if obs.Terminal().Cols != 80 {
		t.Fatal("observer changed the grid")
	}
	readOutput(t, obs, len(coretest.Paint("")))
	if _, err := obs.Write([]byte("ignored")); err != nil {
		t.Fatal(err)
	}
	if err := obs.Resize(5, 5); err != nil {
		t.Fatal(err)
	}
	// Another viewer takes the grid: the observer gets RESIZE and a
	// replacement paint.
	viewer, err := c.Attach(t.Context(), core.AttachRequest{Terminal: term.Address, Cols: 100, Rows: 50})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := obs.Next(t.Context())
	if err != nil || ch.Kind != core.ChunkResize || ch.Size != (core.Size{Cols: 100, Rows: 50}) {
		t.Fatalf("resize notice %+v %v", ch, err)
	}
	if chunks, _ := readOutput(t, obs, len(coretest.Paint(""))); !chunks[0].Repaint {
		t.Fatalf("replacement paint not marked: %+v", chunks)
	}
	if typed, _ := fake.Typed(term.Address); len(typed) != 0 || len(fake.Resizes(term.Address)) != 0 {
		t.Fatal("observer input recorded")
	}
	if err := viewer.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := viewer.Next(t.Context()); !errors.Is(err, core.ErrClosed) {
		t.Fatalf("closed viewer: %v", err)
	}
}

func TestStreamFlowControlAndCatchUp(t *testing.T) {
	t.Parallel()
	const window = 256 << 10
	big := bytes.Repeat([]byte("x"), window+1000)
	tests := []struct {
		name        string
		lag         int
		resizeNotes bool
		wantResize  int
		wantRepaint int // output chunks marked Repaint
		wantOutput  int // bytes of program output seen
	}{
		{name: "no lag: everything arrives", lag: coretest.DefaultLagLimit, wantRepaint: 1, wantOutput: 2*len(big) + 3},
		// The first Output fills the window and queues its rest; the
		// second falls more than the lag limit behind and is replaced by
		// a fresh paint (announced by RESIZE when asked for), after the
		// rest of the frame already begun. Later output follows.
		{name: "catch-up with resize notices", lag: 5000, resizeNotes: true, wantResize: 1, wantRepaint: 2, wantOutput: len(big) + 3},
		{name: "catch-up unmarked without them", lag: 5000, wantRepaint: 1, wantOutput: len(big) + 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fake := coretest.New(t, coretest.WithLagLimit(tt.lag))
			c := fake.Client(t.Context())
			term := fake.Add(core.Terminal{})
			fake.SetScreen(term.Address, "screen")
			s, err := c.Attach(t.Context(), core.AttachRequest{Terminal: term.Address, Cols: 1, Rows: 1, Observe: true, ResizeNotifications: tt.resizeNotes})
			if err != nil {
				t.Fatal(err)
			}
			// Nothing is read yet: the window fills, the rest queues or
			// is dropped for a fresh paint.
			fake.Output(term.Address, big)
			fake.Output(term.Address, big)
			fake.Output(term.Address, []byte("end"))
			fake.Finish(term.Address, core.TerminalEnd{})
			var resizes, repaints int
			var out []byte
			for {
				ch, err := s.Next(t.Context())
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case ch.Kind == core.ChunkResize:
					resizes++
				case ch.Repaint:
					repaints++
				}
				out = append(out, ch.Data...)
			}
			paints := bytes.Count(out, coretest.Paint("screen"))
			if resizes != tt.wantResize || repaints != tt.wantRepaint || len(out)-paints*len(coretest.Paint("screen")) != tt.wantOutput {
				t.Fatalf("resizes %d repaints %d paints %d output %d", resizes, repaints, paints, len(out))
			}
			if !bytes.HasSuffix(out, []byte("end")) {
				t.Fatal("output after the catch-up lost")
			}
		})
	}
}

func TestRepaint(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	term := fake.Add(core.Terminal{Cols: 80, Rows: 24})
	fake.SetScreen(term.Address, "a")
	s, err := c.Attach(t.Context(), core.AttachRequest{Terminal: term.Address, Cols: 80, Rows: 24, Observe: true, ResizeNotifications: true})
	if err != nil {
		t.Fatal(err)
	}
	fake.SetScreen(term.Address, "b")
	fake.Repaint(term.Address)
	var got []string
	for range 3 {
		ch, err := s.Next(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%d %v %q", ch.Kind, ch.Repaint, ch.Data))
	}
	want := []string{
		fmt.Sprintf("%d true %q", core.ChunkOutput, coretest.Paint("a")),
		fmt.Sprintf("%d false \"\"", core.ChunkResize),
		fmt.Sprintf("%d true %q", core.ChunkOutput, coretest.Paint("b")),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if screen, err := c.Read(t.Context(), core.ReadRequest{Terminal: term.Address}); err != nil || screen.Text != "b" || !screen.Complete {
		t.Fatalf("Read %+v %v", screen, err)
	}
}

func TestSubscribe(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	ctx := t.Context()
	lead := fake.Add(core.Terminal{Labels: map[string]string{"role": "agent"}})
	fake.Add(core.Terminal{Labels: map[string]string{"role": "shell"}})
	sub, err := c.Subscribe(ctx, core.SubscribeRequest{Labels: map[string]string{"role": "agent"}})
	if err != nil {
		t.Fatal(err)
	}
	all, err := c.Subscribe(ctx, core.SubscribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if snap := sub.Snapshot(); len(snap.Terminals) != 1 || snap.Terminals[0].Address != lead.Address {
		t.Fatalf("snapshot %+v", snap)
	}
	view := core.NewView(sub.Snapshot())

	fake.SetStatus(lead.Address, working())
	fake.SetStatus(lead.Address, idle())
	fake.SetRecord(lead.Address, "task", &core.Status{State: core.StatusWorking, Title: "build"})
	fake.SetRecord(lead.Address, "task", nil)
	fake.SetTitle(lead.Address, "agent: idle")
	child, err := c.Run(ctx, core.RunRequest{Parent: lead.Address, Labels: map[string]string{"role": "shell"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Label(ctx, child.Address, map[string]string{"role": "agent"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Keep(ctx, child.Address, true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Label(ctx, child.Address, map[string]string{"role": "done"}); err != nil {
		t.Fatal(err)
	}
	fake.Finish(lead.Address, core.TerminalEnd{ExitCode: new(0)})
	if err := c.Remove(ctx, lead.Address); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"status t1", "status t1", "turn t1", "status t1", "status t1", "title t1",
		"labels t3 record", "keep t3", "labels t3", "finished t1", "removed t1",
	}
	var got []string
	var seq uint64
	for range want {
		ev, err := sub.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if ev.Seq <= seq {
			t.Fatalf("seq %d after %d", ev.Seq, seq)
		}
		seq = ev.Seq
		s := string(ev.Type) + " " + ev.Terminal
		if ev.Record != nil && ev.Type == core.EventLabels {
			s += " record"
		}
		if ev.Type == core.EventTurn && (ev.Turn.Turn != 1 || ev.Turn.State != core.StatusIdle) {
			t.Fatalf("turn %+v", ev.Turn)
		}
		got = append(got, s)
		view.Apply(ev)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events\n got %q\nwant %q", got, want)
	}
	if view.Len() != 0 {
		t.Fatalf("view %+v", view.Terminals())
	}
	// The unfiltered subscription heard everything, size and created too.
	var types []core.EventType
	for range 12 {
		ev, err := all.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
	}
	if types[6] != core.EventCreated || slices.Contains(types, core.EventMissed) {
		t.Fatalf("all: %v", types)
	}
}

func TestSubscribeFilters(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	ctx := t.Context()
	a := fake.Add(core.Terminal{Name: "a"})
	b := fake.Add(core.Terminal{Parent: a.Address})
	fake.Add(core.Terminal{State: core.StateFinished})
	tests := []struct {
		name string
		req  core.SubscribeRequest
		want []string
	}{
		{"terminal by name", core.SubscribeRequest{Terminal: "a"}, []string{a.Address}},
		{"children", core.SubscribeRequest{ChildrenOf: "a"}, []string{b.Address}},
		{"docs only", core.SubscribeRequest{Docs: []string{"x"}}, nil},
		{"everything live", core.SubscribeRequest{}, []string{a.Address, b.Address}},
	}
	for _, tt := range tests {
		sub, err := c.Subscribe(ctx, tt.req)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, term := range sub.Snapshot().Terminals {
			got = append(got, term.Address)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
		_ = sub.Close()
	}
}

func TestSubscribeMissed(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t, coretest.WithLagLimit(1))
	c := fake.Client(t.Context())
	term := fake.Add(core.Terminal{Labels: map[string]string{"long": strings.Repeat("v", 64<<10)}})
	sub, err := c.Subscribe(t.Context(), core.SubscribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// Each event carries the 64 KiB label: a few fill the window, then
	// the backlog is replaced by missed and a snapshot.
	for range 8 {
		fake.SetTitle(term.Address, "x")
		if _, err := c.Label(t.Context(), term.Address, map[string]string{"n": "1"}); err != nil {
			t.Fatal(err)
		}
	}
	var missed bool
	for !missed {
		ev, err := sub.Next(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if ev.Type == core.EventMissed {
			missed = true
			if len(ev.Missed.Terminals) != 1 {
				t.Fatalf("missed %+v", ev.Missed)
			}
		}
	}
}

func TestClose(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	term := fake.Add(core.Terminal{})
	s, err := c.Attach(t.Context(), core.AttachRequest{Terminal: term.Address, Cols: 1, Rows: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := fake.Close(); err != nil {
		t.Fatal(err)
	}
	<-c.Done()
	if !errors.Is(c.Err(), core.ErrConnectionLost) {
		t.Fatalf("Err %v", c.Err())
	}
	for {
		if _, err := s.Next(t.Context()); err != nil {
			if !errors.Is(err, core.ErrConnectionLost) {
				t.Fatalf("stream: %v", err)
			}
			break
		}
	}
	if _, err := core.NewClient(t.Context(), fake.Conn()); !errors.Is(err, core.ErrConnectionLost) {
		t.Fatalf("after Close: %v", err)
	}
	fake.Output(term.Address, []byte("nobody listens"))
}

// recorder is a testing.TB that records failures instead of failing.
type recorder struct {
	testing.TB
	mu     sync.Mutex
	errors []string
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
	r.mu.Unlock()
}

func TestMisuseFailsTheTest(t *testing.T) {
	t.Parallel()
	rec := &recorder{TB: t}
	fake := coretest.New(rec)
	fake.SetStatus("x", idle())
	fake.SetRecord("x", "a", nil)
	fake.SetScreen("x", "")
	fake.SetTitle("x", "")
	fake.Output("x", nil)
	fake.Repaint("x")
	fake.Finish("x", core.TerminalEnd{})
	term := fake.Add(core.Terminal{Address: "t5"})
	fake.Add(core.Terminal{Address: "t5"})
	fake.Add(core.Terminal{Name: "BAD"})
	fake.Finish(term.Address, core.TerminalEnd{})
	fake.Finish(term.Address, core.TerminalEnd{})
	if len(rec.errors) != 10 {
		t.Fatalf("%d failures: %q", len(rec.errors), rec.errors)
	}
	if next := fake.Add(core.Terminal{}); next.Address != "t6" {
		t.Fatalf("next address %s", next.Address)
	}
	if fake.Sent("x") != nil || fake.Keys("x") != nil || fake.Resizes("x") != nil || fake.Interrupts("x") != 0 {
		t.Fatal("unknown terminal has records")
	}
	if typed, auto := fake.Typed("x"); typed != nil || auto != nil {
		t.Fatal("unknown terminal has input")
	}
}

func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	c := fake.Client(t.Context())
	term := fake.Add(core.Terminal{})
	s, err := c.Attach(t.Context(), core.AttachRequest{Terminal: term.Address, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	sub, err := c.Subscribe(t.Context(), core.SubscribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for range 50 {
				fake.Output(term.Address, []byte("o"))
				fake.SetStatus(term.Address, core.Status{State: []core.StatusState{core.StatusWorking, core.StatusIdle}[i%2]})
				if _, err := c.Get(t.Context(), term.Address); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Go(func() {
		if _, err := io.ReadAtLeast(s, make([]byte, 400), 200); err != nil {
			t.Error(err)
		}
	})
	wg.Go(func() {
		for range 200 {
			if _, err := sub.Next(t.Context()); err != nil {
				t.Error(err)
				return
			}
		}
	})
	wg.Wait()
}
