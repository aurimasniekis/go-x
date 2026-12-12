//go:build unix

package core_test

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/aurimasniekis/go-x/herdr/core"
)

// An isolated session for tests or sandboxes: write its config with
// Home.Write, start it with Home.CLI and StartServer, connect with
// Home.Dial. A Home refuses the "default" session, so it never reaches
// the user's own core.
func ExampleHome() {
	h := core.Home{Dir: "/tmp/hc1", Session: "sandbox"}
	p, err := h.Paths()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p.Config)
	fmt.Println(p.Socket)
	env, err := h.Env()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(env[3])
	_, err = core.Home{Dir: "/tmp/hc1", Session: "default"}.Paths()
	fmt.Println("default refused:", errors.Is(err, core.ErrInvalid))
	// Output:
	// /tmp/hc1/config/herdr-core/config.toml
	// /tmp/hc1/run/herdr-core/sandbox.sock
	// HC_SESSION=sandbox
	// default refused: true
}

// Start a throwaway core in a [Home], use it and stop it again. Keep
// Dir short: the socket path inside it must fit a Unix socket address.
//
//nolint:testableexamples // needs a running herdr-core, so it is compiled, not run
func ExampleCLI_StartServer() {
	ctx := context.Background()
	dir, err := os.MkdirTemp("/tmp", "hc")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()

	home := core.Home{Dir: dir, Session: "sandbox"}
	if err := home.Write(ctx, nil, core.Config{Shell: []string{"/bin/sh"}, Notes: new(false)}); err != nil {
		fmt.Println(err)
		return
	}
	cli, err := home.CLI(nil) // nil: this machine
	if err != nil {
		fmt.Println(err)
		return
	}
	st, err := cli.StartServer(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _, _ = cli.StopServer(context.WithoutCancel(ctx)) }()
	fmt.Println("started core", st.Version, "pid", st.PID)

	c, err := home.Dial(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close() }()
	r, err := c.Run(ctx, core.RunRequest{Argv: []string{"echo", "hi"}, Wait: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(r.Output)
}

// Find the socket of a session as hc does. lookupEnv stands in for the
// environment, here a CI runner's; nil means os.LookupEnv.
func ExampleSocketPath() {
	env := map[string]string{
		"XDG_RUNTIME_DIR": "/run/ci",
		"XDG_CONFIG_HOME": "/nonexistent", // no config.toml with a socket key
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }

	p, err := core.SocketPath("ci", lookup)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p)

	env["HC_SOCKET"] = "/srv/hc/core.sock" // wins over everything else
	p, _ = core.SocketPath("ci", lookup)
	fmt.Println(p)

	_, err = core.SocketPath("a/b", lookup)
	fmt.Println(errors.Is(err, core.ErrInvalid))
	// Output:
	// /run/ci/herdr-core/ci.sock
	// /srv/hc/core.sock
	// true
}
