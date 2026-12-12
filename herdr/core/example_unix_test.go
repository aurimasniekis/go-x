//go:build unix

package core_test

import (
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/herdr/core"
)

// An isolated session for tests or sandboxes: write its config with
// Home.Write, start it with Home.CLI and StartServer, connect with
// Home.Dial.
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
