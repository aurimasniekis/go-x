package probe_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// A probe runs with one input three times: where nothing is isolated, which is
// the control, then inside the sandbox, and the control again, so that a target
// that stopped answering shows. This example runs all three in one place, so
// the prohibited target is reached and the guarantee is missing.
func ExampleRun() {
	ctx := context.Background()
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = l.Close() }()

	in := probe.Input{Prohibited: []probe.Target{{
		Name: "host service", Kind: probe.TCP, Address: l.Addr().String(), Guarantee: isolation.NoHost,
	}}}

	before, err := probe.Run(ctx, in)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("without a control:", before.Results[0].Level)

	inside, err := probe.Run(ctx, in) // in the sandbox
	if err != nil {
		fmt.Println(err)
		return
	}
	after, err := probe.Run(ctx, in) // outside again
	if err != nil {
		fmt.Println(err)
		return
	}

	// Judge what the sandbox saw against both controls.
	judged := inside.Judge(append(before.Observations(), after.Observations()...))
	for _, f := range judged.Findings() {
		fmt.Println(f.Guarantee, f.Level, f.Detail)
	}
	// Output:
	// without a control: unknown
	// network.no_host missing host service: reached a prohibited target
}

// A helper inside the sandbox reads JSON and writes JSON. Without a control a
// prohibited target shows nothing, even when it is not there.
func ExampleServe() {
	in := `{"prohibited":[{"name":"second network","kind":"interface","address":"absent9"}]}`
	if err := probe.Serve(context.Background(), strings.NewReader(in), os.Stdout); err != nil {
		fmt.Println(err)
	}
	// Output: {"results":[{"target":{"name":"second network","kind":"interface","address":"absent9"},"outcome":"blocked","timeout_ms":2000,"required":false,"level":"unknown","reason":"the control did not reach the target, so nothing is shown"}]}
}
