// Command bootstrapbuild builds the bootstrap binaries for amd64 and arm64 and
// writes them, with a manifest, into a directory that bootstrap.FromFS reads.
//
// Run it in a Go module that requires this one:
//
//	go get -tool github.com/aurimasniekis/go-x/workload/bootstrap/cmd/bootstrapbuild
//	go tool bootstrapbuild -out bin
//
// The binaries are static and built without cgo, with fixed flags: the same
// module versions and Go version give the same bytes in every directory.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/build"
	// What the binary imports, so that a module that requires this command
	// also has the checksums to build the binary.
	_ "github.com/aurimasniekis/go-x/workload/bootstrap/internal/roles"
)

func main() {
	out := flag.String("out", "", "directory to write the binaries and the manifest to")
	flag.Parse()
	if *out == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := build.Run(ctx, build.Options{Out: *out})
	stop()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
