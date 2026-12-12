package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
)

const terminalJSON = `{"address":"t7","name":"review","argv":["sh"],"cwd":"/w","state":"live",
"labels":{"role":"review"},"cols":80,"rows":24,"pid":42,"created_ms":1700000000000,
"screen":"exact","status":{"state":"idle","app":"x"},"turn":3}`

// golden is one typed method call checked against the params it sends.
type golden struct {
	name   string
	method string
	call   func(ctx context.Context, c *core.Client) (any, error)
	params string
	result string
	check  func(t *testing.T, got any)
}

func runGolden(t *testing.T, tests []golden, opts ...core.Option) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var params json.RawMessage
			var result any
			if err := json.Unmarshal([]byte(tt.result), &result); err != nil {
				t.Fatalf("bad result JSON: %v", err)
			}
			c, _ := newClient(t, fakecore.Hello{}, replyWith(tt.method, result, &params), opts...)
			got, err := tt.call(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			mustJSON(t, params, tt.params)
			if tt.check != nil {
				tt.check(t, got)
			}
		})
	}
}

func TestTerminalMethods(t *testing.T) {
	t.Parallel()
	runGolden(t, []golden{
		{
			name: "run full", method: "terminal.run",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.Run(ctx, core.RunRequest{
					Argv: []string{"sh", "-c", "echo hi"}, Name: "w", Cwd: "/w", On: "box",
					Env: map[string]string{"A": "1"}, Labels: map[string]string{"k": "v"},
					Parent: "t1", NoNotify: true, OutliveParent: true, Remove: true, Keep: true,
					Wait: true, Timeout: 1500 * time.Millisecond, Size: &core.Size{Cols: 100, Rows: 30},
					Display: &core.Display{FG: "#ffffff", Cell: []int{8, 16}},
				})
			},
			params: `{"argv":["sh","-c","echo hi"],"name":"w","cwd":"/w","on":"box","env":{"A":"1"},
				"labels":{"k":"v"},"parent":"t1","no_notify":true,"outlive_parent":true,"rm":true,
				"keep":true,"wait":true,"timeout":1.5,"size":{"cols":100,"rows":30},
				"display":{"fg":"#ffffff","cell":[8,16]},"caller":"t9"}`,
			result: `{"address":"t7","argv":["sh"],"cwd":"/","state":"finished","labels":{},"cols":80,"rows":24,
				"created_ms":5,"screen":"exact","output":"hi","wait":{"terminal":"t7","ended":true,"reason":"exit",
				"turn":0,"exit_code":0,"children":[]}}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				r := as[*core.RunResult](t, got)
				if r.Address != "t7" || r.Output != "hi" || r.Wait == nil || r.Wait.Reason != core.WaitExit || *r.Wait.ExitCode != 0 {
					t.Fatalf("%+v", r)
				}
			},
		},
		{
			name: "run empty is the shell", method: "terminal.run",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.Run(ctx, core.RunRequest{Line: "ls | wc -l", NoParent: true})
			},
			params: `{"line":"ls | wc -l","no_parent":true,"caller":"t9"}`,
			result: terminalJSON,
		},
		{
			name: "list", method: "terminal.list",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.List(ctx, core.ListRequest{All: true, Labels: map[string]string{"a": "b"}, On: "box"})
			},
			params: `{"all":true,"labels":{"a":"b"},"on":"box"}`,
			result: `{"terminals":[` + terminalJSON + `],"hidden_finished":2,"machines":[{"name":"box","target":"box",
				"id":"x","host":"box","version":"0.1.23","state":"connected"}]}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				r := as[*core.ListResult](t, got)
				if len(r.Terminals) != 1 || r.HiddenFinished != 2 || r.Machines[0].State != core.MachineConnected {
					t.Fatalf("%+v", r)
				}
				tm := r.Terminals[0]
				if !tm.Live() || tm.Created().UnixMilli() != 1700000000000 || *tm.PID != 42 || tm.Status.State != core.StatusIdle {
					t.Fatalf("%+v", tm)
				}
				if _, ok := tm.Finished(); ok {
					t.Fatal("finished")
				}
			},
		},
		{
			name: "list empty", method: "terminal.list",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.List(ctx, core.ListRequest{})
			},
			params: `{}`,
			result: `{"terminals":[],"hidden_finished":0,"machines":[]}`,
		},
		{
			name: "get", method: "terminal.get",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.Get(ctx, "review") },
			params: `{"terminal":"review","caller":"t9"}`,
			result: terminalJSON,
			check: func(t *testing.T, got any) {
				t.Helper()
				if as[*core.Terminal](t, got).Labels["role"] != "review" {
					t.Fatalf("%+v", got)
				}
			},
		},
		{
			name: "kill", method: "terminal.kill",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.Kill(ctx, "t7") },
			params: `{"terminal":"t7","caller":"t9"}`,
			result: `{"address":"t7","argv":[],"cwd":"/","state":"finished","labels":{},"cols":1,"rows":1,
				"created_ms":1,"finished_ms":2000,"reason":"killed","signal":15,"screen":"exact"}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				tm := as[*core.Terminal](t, got)
				when, ok := tm.Finished()
				if !ok || when.UnixMilli() != 2000 || tm.Reason != core.ReasonKilled || *tm.Signal != 15 {
					t.Fatalf("%+v", tm)
				}
			},
		},
		{
			name: "remove", method: "terminal.rm",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return nil, c.Remove(ctx, "t7") },
			params: `{"terminal":"t7","caller":"t9"}`,
			result: `{"removed":"t7"}`,
		},
		{
			name: "keep off", method: "terminal.keep",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.Keep(ctx, "t7", false) },
			params: `{"terminal":"t7","keep":false}`,
			result: terminalJSON,
		},
		{
			name: "label", method: "terminal.label",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.Label(ctx, "t7", map[string]string{"role": "", "x": "y"})
			},
			params: `{"terminal":"t7","labels":{"role":"","x":"y"}}`,
			result: terminalJSON,
		},
		{
			name: "label nil", method: "terminal.label",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.Label(ctx, "t7", nil) },
			params: `{"terminal":"t7","labels":{}}`,
			result: terminalJSON,
		},
		{
			name: "read", method: "terminal.read",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.Read(ctx, core.ReadRequest{Terminal: "t7", Lines: 50})
			},
			params: `{"terminal":"t7","lines":50,"caller":"t9"}`,
			result: `{"text":"$ ","complete":true,"how":"history"}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if s := as[*core.Screen](t, got); s.Text != "$ " || !s.Complete || s.How != "history" {
					t.Fatalf("%+v", s)
				}
			},
		},
		{
			name: "send", method: "terminal.send",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.Send(ctx, core.SendRequest{Terminal: "t7", Text: "hi", Force: true, If: core.StatusIdle, Wait: true, Timeout: time.Minute})
			},
			params: `{"terminal":"t7","text":"hi","force":true,"if":"idle","wait":true,"timeout":60,"caller":"t9"}`,
			result: `{"status":"idle","turn":4,"started":true}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if r := as[*core.SendResult](t, got); r.Status != core.StatusIdle || r.Turn != 4 || !*r.Started {
					t.Fatalf("%+v", r)
				}
			},
		},
		{
			name: "wait children", method: "terminal.wait",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.Wait(ctx, core.WaitRequest{Children: core.ChildrenAll, Output: "ready", Timeout: 2 * time.Second})
			},
			params: `{"children":"all","output":"ready","timeout":2,"caller":"t9"}`,
			result: `{"terminal":"t9","ended":false,"reason":"timeout","turn":1,"children":[{"terminal":"t10",
				"ended":false,"reason":"running","turn":0,"children":[]}]}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if r := as[*core.WaitResult](t, got); r.Ended || r.Reason != core.WaitTimeout || r.Children[0].Reason != core.WaitRunning {
					t.Fatalf("%+v", r)
				}
			},
		},
		{
			name: "keys", method: "terminal.keys",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.Keys(ctx, "t7", "ctrl+c", "enter") },
			params: `{"terminal":"t7","keys":["ctrl+c","enter"],"caller":"t9"}`,
			result: `{"turn":2}`,
		},
		{
			name: "interrupt", method: "terminal.interrupt",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.Interrupt(ctx, "t7", 250*time.Millisecond)
			},
			params: `{"terminal":"t7","timeout":0.25}`,
			result: `{"outcome":"stopped","key":"esc"}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if r := as[*core.InterruptResult](t, got); r.Outcome != core.OutcomeStopped || r.Key != "esc" {
					t.Fatalf("%+v", r)
				}
			},
		},
	}, core.WithCaller("t9"))
}

func TestKeysNeedsKeys(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{}, nil)
	if _, err := c.Keys(t.Context(), "t7"); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestUnsupportedMethod(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{Methods: []string{"hello"}}, nil)
	calls := []func() error{
		func() error { _, err := c.Run(t.Context(), core.RunRequest{}); return err },
		func() error { _, err := c.List(t.Context(), core.ListRequest{}); return err },
		func() error { _, err := c.Get(t.Context(), "t1"); return err },
		func() error { return c.Remove(t.Context(), "t1") },
		func() error { _, err := c.Read(t.Context(), core.ReadRequest{}); return err },
		func() error { _, err := c.Send(t.Context(), core.SendRequest{}); return err },
		func() error { _, err := c.Wait(t.Context(), core.WaitRequest{}); return err },
		func() error { _, err := c.Keys(t.Context(), "t1", "a"); return err },
		func() error { _, err := c.Interrupt(t.Context(), "t1", 0); return err },
	}
	for i, call := range calls {
		if err := call(); !errors.Is(err, core.ErrUnsupported) {
			t.Errorf("call %d: %v", i, err)
		}
	}
}

func TestTerminalErrors(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{}, func(f *fakecore.Core, r fakecore.Request) bool {
		_ = f.ReplyError(r, fakecore.RPCError{Kind: "not_found", Message: "no terminal"})
		return true
	})
	calls := []func() error{
		func() error { _, err := c.Run(t.Context(), core.RunRequest{}); return err },
		func() error { _, err := c.List(t.Context(), core.ListRequest{}); return err },
		func() error { _, err := c.Get(t.Context(), "t1"); return err },
		func() error { _, err := c.Read(t.Context(), core.ReadRequest{}); return err },
		func() error { _, err := c.Send(t.Context(), core.SendRequest{}); return err },
		func() error { _, err := c.Wait(t.Context(), core.WaitRequest{}); return err },
		func() error { _, err := c.Keys(t.Context(), "t1", "a"); return err },
		func() error { _, err := c.Interrupt(t.Context(), "t1", 0); return err },
	}
	for i, call := range calls {
		if err := call(); core.KindOf(err) != core.KindNotFound {
			t.Errorf("call %d: %v", i, err)
		}
	}
}

// as asserts got's type.
func as[T any](t *testing.T, got any) T {
	t.Helper()
	v, ok := got.(T)
	if !ok {
		t.Fatalf("got %T", got)
	}
	return v
}
