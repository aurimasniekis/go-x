package gate

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// listen runs a canary on the loopback and returns where it listens.
func listen(t *testing.T, value string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- canary(ctx, "127.0.0.1", 0, value, w)
		_ = w.Close()
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	line, err := bufio.NewReader(r).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var l Listening
	if err := json.Unmarshal(line, &l); err != nil || len(l.Listening) != 1 {
		t.Fatalf("listening line %q: %v", line, err)
	}
	return l.Listening[0]
}

// A canary answers its value and nothing else, with less than it was sent.
func TestCanaryAnswersOnlyItsValue(t *testing.T) {
	t.Parallel()
	at := listen(t, "the-value-of-this-start")
	if got := ask(t.Context(), at, "the-value-of-this-start", 2*time.Second); got != probe.Reached {
		t.Errorf("its value: %s", got)
	}
	for _, other := range []string{"the-value-of-another", "the-value-of-this-start!", CanaryReply} {
		if got := ask(t.Context(), at, other, 100*time.Millisecond); got != probe.TimedOut {
			t.Errorf("%q: %s", other, got)
		}
	}
	if len(CanaryReply) >= len("the-value-of-this-start") || len(CanaryReply) >= len(ProbeDatagram) {
		t.Error("the answer is not shorter than what asks for it")
	}
}

// The operator's canary is asked by an ordinary UDP attempt of probe, which
// sends [ProbeDatagram]; one of the platform by [Probe] with its value.
func TestProbeReachesCanaries(t *testing.T) {
	t.Parallel()
	operators, own := listen(t, ProbeDatagram), listen(t, "secret-of-the-start")
	target := func(name, address, value string) probe.Target {
		return probe.Target{Name: name, Kind: probe.UDP, Address: address, Guarantee: isolation.NoHost, Query: value}
	}
	in := probe.Input{TimeoutMillis: 2000, Prohibited: []probe.Target{
		target("operators", operators, ""), target("own", own, "secret-of-the-start"),
	}}
	out, err := Probe(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range out.Results {
		if r.Outcome != probe.Reached {
			t.Errorf("%s: %s", r.Target.Name, r.Outcome)
		}
	}
}

func TestCanaryRefusesToListenEverywhere(t *testing.T) {
	t.Parallel()
	for _, addresses := range []string{"0.0.0.0", "::", "", "host.example.com"} {
		if err := canary(t.Context(), addresses, 0, "v", io.Discard); err == nil {
			t.Errorf("%q was accepted", addresses)
		}
	}
}
