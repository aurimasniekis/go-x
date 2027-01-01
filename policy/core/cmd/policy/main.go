// Command policy checks, tries and tests policy files. Run "policy help" for
// the commands, the set file and the exit codes.
//
//	go run github.com/aurimasniekis/go-x/policy/core/cmd/policy@latest help
package main

import (
	"context"
	"os"
	"os/signal"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
