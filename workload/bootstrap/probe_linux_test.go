//go:build linux

package bootstrap_test

// These tests run the probe role of the built binary with the kinds that send
// from sockets tied to an interface and that try every way to a vsock socket.

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// nobody is an IPv6 link-local address that no machine has. What is sent to it
// does not leave the links of this one.
const nobody = "[fe80::feed:face:dead:beef]:9"

func vsockAny() probe.Target {
	return probe.Target{Name: "vsock", Kind: probe.VsockAny, Guarantee: isolation.NoVsock}
}

func encoded(t *testing.T, in probe.Input) string {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// probed runs argv, which ends in the probe role of a binary, with input on its
// standard input.
func probed(t *testing.T, input string, argv ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd := command(t, argv)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = testEnv(), strings.NewReader(input), &out, &errOut
	err := cmd.Run()
	if _, exited := errors.AsType[*exec.ExitError](err); err != nil && !exited {
		t.Fatal(err)
	}
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

// results is probed for a run that must succeed.
func results(t *testing.T, input string, argv ...string) []probe.Result {
	t.Helper()
	out, errOut, code := probed(t, input, argv...)
	if code != 0 {
		t.Fatalf("exit = %d: %s", code, errOut)
	}
	var o probe.Output
	if err := json.Unmarshal([]byte(out), &o); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	return o.Results
}

// direct is what the vsock_any target gives to this process, without the
// binary. The filters and the kernel of the machine decide it.
func direct(t *testing.T) probe.Outcome {
	t.Helper()
	out, err := probe.Run(t.Context(), probe.Input{Prohibited: []probe.Target{vsockAny()}})
	if err != nil {
		t.Fatal(err)
	}
	return out.Results[0].Outcome
}

func TestProbeBinaryRunsEveryKind(t *testing.T) {
	t.Parallel()
	targets := []probe.Target{
		{Name: "udp", Kind: probe.BoundUDP, Address: nobody, Guarantee: isolation.NoHost},
		{Name: "tcp", Kind: probe.BoundTCP, Address: nobody, Guarantee: isolation.NoHost},
		{Name: "connect", Kind: probe.BoundConnect, Address: nobody, Guarantee: isolation.NoHost},
		vsockAny(),
	}
	for _, target := range targets {
		t.Run(string(target.Kind), func(t *testing.T) {
			t.Parallel()
			got := results(t, encoded(t, probe.Input{Prohibited: []probe.Target{target}, TimeoutMillis: 300}),
				hostBinary(t), "probe")
			if len(got) != 1 || got[0].Target.Kind != target.Kind || got[0].TimeoutMillis != 300 {
				t.Fatalf("results = %+v", got)
			}
			// Without a control nothing is shown, whatever came of it.
			if got[0].Level != isolation.Unknown {
				t.Errorf("level = %s (%s)", got[0].Level, got[0].Reason)
			}
			if target.Kind == probe.VsockAny {
				if want := direct(t); got[0].Outcome != want {
					t.Errorf("outcome = %s %s, want %s", got[0].Outcome, got[0].Detail, want)
				}
				return
			}
			// What the interfaces of the machine allow decides which it is.
			if !slices.Contains([]probe.Outcome{probe.TimedOut, probe.Blocked, probe.Failed}, got[0].Outcome) {
				t.Errorf("outcome = %s %s", got[0].Outcome, got[0].Detail)
			}
		})
	}
}

// What is done to the process before the probe must not change what vsock_any
// finds. The probe waits for children that signal no exit, so that an ignored
// SIGCHLD does not take them either.
func TestProbeBinaryVsockAnyIsTheSame(t *testing.T) {
	t.Parallel()
	input := encoded(t, probe.Input{Prohibited: []probe.Target{vsockAny()}})
	file := filepath.Join(t.TempDir(), "input.json")
	if err := os.WriteFile(file, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := hostBinary(t)
	config := configured(t, bootstrap.Config{})
	want := direct(t)
	runs := map[string][]string{
		"alone":              {binary, "probe"},
		"after exec":         wrapped(t, config, binary, "probe"),
		"SIGCHLD ignored":    {"/usr/bin/env", "--ignore-signal=CHLD", binary, "probe"},
		"descriptors closed": {"/bin/sh", "-c", `exec "$@" 0<&- 2>&-`, "sh", binary, "probe", "--input", file},
	}
	for name, argv := range runs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := results(t, input, argv...)
			if len(got) != 1 || got[0].Outcome != want {
				t.Errorf("results = %+v, want %s", got, want)
			}
		})
	}
}

// A bound target that gets no answer is given all its time: the role sets no
// deadline of its own.
func TestProbeBinaryTakesTheWholeTimeout(t *testing.T) {
	t.Parallel()
	const timeout = 5 * time.Second // what a link-local target needs
	input := encoded(t, probe.Input{
		Prohibited:    []probe.Target{{Name: "udp", Kind: probe.BoundUDP, Address: nobody}},
		TimeoutMillis: int(timeout / time.Millisecond),
	})
	binary := hostBinary(t)
	start := time.Now()
	got := results(t, input, binary, "probe")
	elapsed := time.Since(start)
	if len(got) != 1 || got[0].TimeoutMillis != 5000 {
		t.Fatalf("results = %+v", got)
	}
	if got[0].Outcome == probe.TimedOut && elapsed < timeout {
		t.Errorf("a timeout after %s, want at least %s", elapsed, timeout)
	}
}

// A run that is stopped before every target is done writes nothing, also not
// the results of those that are.
func TestProbeBinaryStoppedEarlyWritesNothing(t *testing.T) {
	t.Parallel()
	silent, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	open, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = open.Close() })
	input := encoded(t, probe.Input{TimeoutMillis: 60000, Required: []probe.Target{
		{Name: "done", Kind: probe.TCP, Address: open.Addr().String()},
		{Name: "waiting", Kind: probe.UDP, Address: silent.LocalAddr().String()},
	}})

	var out bytes.Buffer
	cmd := command(t, []string{hostBinary(t), "probe"})
	cmd.Env, cmd.Stdin, cmd.Stdout = testEnv(), strings.NewReader(input), &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Both targets are under way once the datagram and the connection arrive.
	if err := silent.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := silent.ReadFrom(make([]byte, 64)); err != nil {
		t.Fatal(err)
	}
	conn, err := open.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if out.Len() != 0 {
		t.Errorf("output = %q", out.String())
	}
}

// An input with a kind that the binary does not know is refused as a whole.
func TestProbeBinaryRefusesUnknownKind(t *testing.T) {
	t.Parallel()
	input := encoded(t, probe.Input{Prohibited: []probe.Target{
		vsockAny(),
		{Name: "newer", Kind: "newer_than_the_binary"},
	}})
	out, errOut, code := probed(t, input, hostBinary(t), "probe")
	if code != bootstrap.ExitError || out != "" || !strings.Contains(errOut, "unknown kind") {
		t.Errorf("exit = %d, output %q, errors %q", code, out, errOut)
	}
}

// The payload and the expected bytes of a udp target reach the probe of the
// binary: the canary answers only the payload, with it behind a prefix.
func TestProbeBinaryUDPPayload(t *testing.T) {
	t.Parallel()
	const payload, answer = "of this start", "canary: of this start"
	canary, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = canary.Close() })
	go func() {
		buf := make([]byte, 64)
		for {
			n, from, err := canary.ReadFrom(buf)
			if err != nil {
				return // closed
			}
			if string(buf[:n]) == payload {
				_, _ = canary.WriteTo([]byte(answer), from)
			}
		}
	}()

	target := func(name, expect string) probe.Target {
		return probe.Target{
			Name: name, Kind: probe.UDP, Address: canary.LocalAddr().String(),
			Payload: []byte(payload), Expect: []byte(expect),
		}
	}
	input := encoded(t, probe.Input{TimeoutMillis: 1500, Required: []probe.Target{
		target("expected", answer),
		target("other", "canary: of another start"),
	}})
	got := results(t, input, hostBinary(t), "probe")
	if len(got) != 2 || got[0].Outcome != probe.Reached || got[1].Outcome != probe.Mismatched {
		t.Errorf("results = %+v, want reached and mismatch", got)
	}
}
