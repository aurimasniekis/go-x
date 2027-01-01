// Command bootstrap is the helper binary inside workloads. Build it with
// cmd/bootstrapbuild; see the bootstrap package for its roles.
package main

import (
	"context"
	"os"
	"syscall"

	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/roles"
)

func main() {
	os.Exit(roles.Main(context.Background(), roles.Process{
		Args:    os.Args[1:],
		Environ: os.Environ(),
		Stdin:   os.Stdin,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		Exec:    syscall.Exec,
		Relay:   relay.Run,
	}))
}
