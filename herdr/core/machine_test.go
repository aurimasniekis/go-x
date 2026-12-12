package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
	"github.com/aurimasniekis/go-x/hostexec"
)

const machineJSON = `{"name":"box","target":"box","id":"abc","host":"box","version":"0.1.23"}`

func TestMachineAndServerMethods(t *testing.T) {
	t.Parallel()
	runGolden(t, []golden{
		{
			name: "add", method: "machine.add",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.AddMachine(ctx, core.AddMachineRequest{Target: "me@box:2222", Name: "box", Session: "s", Temporary: true})
			},
			params: `{"target":"me@box:2222","name":"box","session":"s","temporary":true}`,
			result: machineJSON,
			check: func(t *testing.T, got any) {
				t.Helper()
				if m := as[*core.Machine](t, got); m.Name != "box" || m.Version != "0.1.23" {
					t.Fatalf("%+v", m)
				}
			},
		},
		{
			name: "list", method: "machine.list",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.Machines(ctx) },
			params: `{}`,
			result: `{"machines":[{"name":"box","target":"box","id":"abc","host":"box","version":"0.1.23","state":"needs_login","why":"login","since_ms":5}]}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				ms := as[[]core.MachineView](t, got)
				if len(ms) != 1 || ms[0].State != core.MachineNeedsLogin || *ms[0].SinceMS != 5 || ms[0].Name != "box" {
					t.Fatalf("%+v", ms)
				}
			},
		},
		{
			name: "list empty", method: "machine.list",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.Machines(ctx) },
			params: `{}`,
			result: `{"machines":null}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if ms := as[[]core.MachineView](t, got); ms == nil {
					t.Fatal("nil machines")
				}
			},
		},
		{
			name: "connect", method: "machine.connect",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.ConnectMachine(ctx, "box") },
			params: `{"machine":"box"}`,
			result: `{"name":"box","target":"box","id":"abc","host":"box","version":"0.1.23","state":"connected"}`,
		},
		{
			name: "rename", method: "machine.rename",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.RenameMachine(ctx, "box", "vps") },
			params: `{"machine":"box","new_name":"vps"}`,
			result: machineJSON,
		},
		{
			name: "remove", method: "machine.rm",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return nil, c.RemoveMachine(ctx, "box", true) },
			params: `{"machine":"box","ssh_only":true}`,
			result: `{"removed":"box"}`,
		},
		{
			name: "status", method: "server.status",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.ServerStatus(ctx) },
			params: `{}`,
			result: `{"core":{"id":"x","name":"n"},"version":"0.1.23","pid":7,"uptime_ms":1000,
				"holder":{"pid":8,"instance":"i","current":true,"terminals":2},"holders":[],"live":2,"finished":1}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if s := as[*core.ServerStatus](t, got); s.PID != 7 || !s.Holder.Current || s.Live != 2 {
					t.Fatalf("%+v", s)
				}
			},
		},
		{
			name: "stop", method: "server.stop",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return nil, c.StopServer(ctx) },
			params: `{}`,
			result: `{"stopped":true}`,
		},
		{
			name: "restart keeping the environment", method: "server.restart",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return nil, c.RestartServer(ctx, nil) },
			params: `{}`,
			result: `{"stopped":true}`,
		},
		{
			name: "restart with an environment", method: "server.restart",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return nil, c.RestartServer(ctx, map[string]string{"PATH": "/bin"})
			},
			params: `{"environment":{"PATH":"/bin"}}`,
			result: `{"stopped":true}`,
		},
		{
			name: "templates", method: "templates.list",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.Templates(ctx) },
			params: `{}`,
			result: `{"templates":[{"name":"review","description":"d","command":"claude"}]}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if ts := as[[]core.TemplateInfo](t, got); len(ts) != 1 || ts[0].Command != "claude" {
					t.Fatalf("%+v", ts)
				}
			},
		},
		{
			name: "templates empty", method: "templates.list",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.Templates(ctx) },
			params: `{}`,
			result: `{"templates":null}`,
		},
		{
			name: "discover", method: "rpc.discover",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.Discover(ctx) },
			params: `{}`,
			result: `{"openrpc":"1.3.2"}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if d := as[json.RawMessage](t, got); string(d) != `{"openrpc":"1.3.2"}` {
					t.Fatalf("%s", d)
				}
			},
		},
	})
}

func TestRestartServerChecks(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{Features: []string{"attach"}}, nil)
	if err := c.RestartServer(t.Context(), map[string]string{"PATH": "/bin"}); !errors.Is(err, core.ErrUnsupported) {
		t.Errorf("without feature: %v", err)
	}
	c2, _ := newClient(t, fakecore.Hello{}, nil)
	if err := c2.RestartServer(t.Context(), map[string]string{"HOME": "/"}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("without PATH: %v", err)
	}
}

func TestMachineErrors(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{}, func(f *fakecore.Core, r fakecore.Request) bool {
		_ = f.ReplyError(r, fakecore.RPCError{Kind: "denied", Message: "no"})
		return true
	})
	calls := []func() error{
		func() error { _, err := c.AddMachine(t.Context(), core.AddMachineRequest{}); return err },
		func() error { _, err := c.Machines(t.Context()); return err },
		func() error { _, err := c.ConnectMachine(t.Context(), "b"); return err },
		func() error { _, err := c.RenameMachine(t.Context(), "a", "b"); return err },
		func() error { _, err := c.ServerStatus(t.Context()); return err },
		func() error { _, err := c.Templates(t.Context()); return err },
		func() error { _, err := c.Discover(t.Context()); return err },
	}
	for i, call := range calls {
		if err := call(); core.KindOf(err) != core.KindDenied {
			t.Errorf("call %d: %v", i, err)
		}
	}
}

func TestMachineVia(t *testing.T) {
	t.Parallel()
	ssh, err := hostexec.SSH("box")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ssh.Close() })
	req, err := core.MachineVia(ssh, "box")
	if err != nil {
		t.Fatal(err)
	}
	if req.Name != "box" || !strings.HasPrefix(req.Via, "ssh ") || !strings.HasSuffix(req.Via, "box") || req.Target != "" {
		t.Fatalf("%+v", req)
	}
	if _, err := core.MachineVia(hostexec.Local(), "here"); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("local: %v", err)
	}
	if _, err := core.MachineVia(nil, "x"); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("nil: %v", err)
	}
	if _, err := core.MachineVia(ssh, ""); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("no name: %v", err)
	}
}
