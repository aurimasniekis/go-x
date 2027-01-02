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

// A udp target can send a value of this start and count only an answer that
// holds it. Here a canary that answers something else stands where an echo was
// expected: someone answered, so nothing is shown.
func ExampleRun_payload() {
	ctx := context.Background()
	var lc net.ListenConfig
	c, err := lc.ListenPacket(ctx, "udp", "127.0.0.1:0")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close() }()
	go func() {
		buf := make([]byte, probe.MaxPayload)
		for {
			_, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = c.WriteTo([]byte("someone else"), from)
		}
	}()

	value := []byte("a random value of this start")
	out, err := probe.Run(ctx, probe.Input{Required: []probe.Target{{
		Name: "canary", Kind: probe.UDP, Address: c.LocalAddr().String(), Payload: value, Expect: value,
	}}})
	if err != nil {
		fmt.Println(err)
		return
	}
	r := out.Results[0]
	fmt.Println(r.Outcome, r.Level)
	// Output: mismatch missing
}

// A bound target sends from a socket tied to each interface and looks whether
// the address was resolved there, so a route is not needed. Its finding names
// the probe behind it. This example judges what such a probe saw.
func ExampleOutput_Findings() {
	target := probe.Target{
		Name: "host", Kind: probe.BoundUDP, Address: "192.0.2.1:53", Guarantee: isolation.NoHost,
	}
	control := []probe.Observation{{Target: target, Outcome: probe.Reached, TimeoutMillis: 2000}}
	inside := probe.Output{Results: []probe.Result{{
		Target: target, Outcome: probe.TimedOut, TimeoutMillis: 2000,
	}}}
	for _, f := range inside.Judge(control).Findings() {
		fmt.Println(f.Guarantee, f.Level, f.Probes)
	}
	// Output: network.no_host enforced [bound_udp]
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
