// Command podgate is the helper binary of workload/kubernetes: the start gate
// of a workload Pod, and the Pods that the platform checks it with. Build it
// without cgo and put it at /podgate in an image:
//
//	CGO_ENABLED=0 go build -o podgate ./cmd/podgate
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
)

func main() { os.Exit(run()) }

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return gate.Main(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
}
