//go:build unix

package core_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/hostexec"
)

func fakeCLI(t *testing.T) (core.CLI, string) {
	t.Helper()
	dir := t.TempDir()
	fakeInstall(t, filepath.Join(dir, "bin"), "herdr-core")
	args := filepath.Join(dir, "args")
	host := fakeHost(t, filepath.Join(dir, "bin")+":"+sysPath, dir, args, "HERDR_CORE_FAKE_CLI=1")
	return core.CLI{Host: host, Session: "s1", Env: []string{"X_TEST=e"}, Unset: []string{"HC_TERMINAL_ID"}}, args
}

func TestCLI(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		run      func(c core.CLI) (any, error)
		wantArgs string
		check    func(t *testing.T, got any)
	}{
		{
			name:     "start",
			run:      func(c core.CLI) (any, error) { return c.StartServer(t.Context()) },
			wantArgs: "--json server start|e|s1|false",
			check: func(t *testing.T, got any) {
				t.Helper()
				if s := as[*core.ServerStatus](t, got); s.Core.Name != "fake" {
					t.Fatalf("%+v", s)
				}
			},
		},
		{
			name:     "stop",
			run:      func(c core.CLI) (any, error) { return c.StopServer(t.Context()) },
			wantArgs: "--json server stop|e|s1|false",
			check: func(t *testing.T, got any) {
				t.Helper()
				if !as[bool](t, got) {
					t.Fatal("not stopped")
				}
			},
		},
		{
			name: "update",
			run: func(c core.CLI) (any, error) {
				return c.Update(t.Context(), core.UpdateRequest{Version: "0.2.0", Force: true})
			},
			wantArgs: "--json update --version 0.2.0 --force|e|s1|false",
			check: func(t *testing.T, got any) {
				t.Helper()
				if string(as[json.RawMessage](t, got)) != `{"updated":true}` {
					t.Fatalf("%s", got)
				}
			},
		},
		{
			name:     "update from file",
			run:      func(c core.CLI) (any, error) { return c.Update(t.Context(), core.UpdateRequest{From: "/x/herdr-core"}) },
			wantArgs: "--json update --from /x/herdr-core|e|s1|false",
		},
		{
			name:     "update machine",
			run:      func(c core.CLI) (any, error) { return c.UpdateMachine(t.Context(), "box") },
			wantArgs: "--json machine update box|e|s1|false",
		},
		{
			name:     "version",
			run:      func(c core.CLI) (any, error) { return c.Version(t.Context()) },
			wantArgs: "--version|e|s1|false",
			check: func(t *testing.T, got any) {
				t.Helper()
				if as[string](t, got) != "0.1.23" {
					t.Fatalf("%v", got)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, args := fakeCLI(t)
			got, err := tt.run(c)
			if err != nil {
				t.Fatal(err)
			}
			if a := readArgs(t, args); a != tt.wantArgs {
				t.Fatalf("args %q, want %q", a, tt.wantArgs)
			}
			if tt.check != nil {
				tt.check(t, got)
			}
		})
	}
}

// TestCLIUnset is not parallel: it sets HC_TERMINAL_ID in this process,
// which the CLI must remove from what hc inherits.
func TestCLIUnset(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", "t1")
	c, args := fakeCLI(t)
	if _, err := c.Version(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := readArgs(t, args); a != "--version|e|s1|false" {
		t.Fatalf("args %q", a)
	}
	c.Unset = nil
	if _, err := c.Version(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := readArgs(t, args); a != "--version|e|s1|true" {
		t.Fatalf("without Unset: args %q", a)
	}
}

func TestCLIErrors(t *testing.T) {
	t.Parallel()
	c, _ := fakeCLI(t)
	_, err := c.UpdateMachine(t.Context(), "gone")
	if e, ok := errors.AsType[*core.Error](err); !ok || e.Kind != core.KindMachineUnknown || e.Hint == "" || e.Method != "hc --json machine update gone" {
		t.Fatalf("hc error: %v", err)
	}
	// A program that fails without hc's JSON error report.
	plain := core.CLI{Host: c.Host, Path: "/bin/sh"}
	if _, err := plain.StartServer(t.Context()); err == nil {
		t.Fatal("plain failure accepted")
	} else if _, ok := errors.AsType[*hostexec.ExitError](err); !ok {
		t.Fatalf("plain failure: %v", err)
	}
	if _, err := c.UpdateMachine(t.Context(), ""); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("empty machine: %v", err)
	}
	if _, err := c.Update(t.Context(), core.UpdateRequest{From: "/x", Version: "1.0.0"}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("from and version: %v", err)
	}
	missing := core.CLI{Host: fakeHost(t, t.TempDir()+":"+sysPath, t.TempDir(), "")}
	if _, err := missing.Version(t.Context()); !errors.Is(err, hostexec.ErrNotFound) {
		t.Fatalf("not installed: %v", err)
	}
	explicit := core.CLI{Host: c.Host, Path: "/nonexistent/hc"}
	if _, err := explicit.Version(t.Context()); err == nil {
		t.Fatal("missing path accepted")
	}
}
