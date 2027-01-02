package probe_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

func TestUDPPayload(t *testing.T) {
	t.Parallel()

	secret := []byte("value of this start \x00\xff")
	fixed := func(answer []byte) func([]byte) []byte { return func([]byte) []byte { return answer } }
	// late answers something else first and echoes from the second datagram.
	late := func() func([]byte) []byte {
		seen := 0 // only the goroutine of serve reads and writes it
		return func(b []byte) []byte {
			if seen++; seen < 2 {
				return []byte("not yet")
			}
			return b
		}
	}
	deep := append(bytes.Repeat([]byte{'.'}, 4000), secret...)

	for name, tc := range map[string]struct {
		reply           func([]byte) []byte
		payload, expect []byte
		want            probe.Outcome
	}{
		"echo":              {echo, secret, secret, probe.Reached},
		"held in more":      {func(b []byte) []byte { return slices.Concat([]byte("re: "), b, []byte("!")) }, secret, secret, probe.Reached},
		"expect alone":      {fixed([]byte("pong canary")), nil, []byte("canary"), probe.Reached},
		"default payload":   {echo, nil, []byte("isolation-probe"), probe.Reached},
		"payload alone":     {echo, secret, nil, probe.Reached},
		"far in the answer": {fixed(deep), nil, secret, probe.Reached},
		"after another":     {late(), secret, secret, probe.Reached},
		"largest":           {echo, bytes.Repeat([]byte{'a'}, probe.MaxPayload), bytes.Repeat([]byte{'a'}, probe.MaxPayload), probe.Reached},
		"mismatch":          {fixed([]byte("something else")), secret, secret, probe.Mismatched},
		"part of it":        {fixed(secret[:len(secret)-1]), secret, secret, probe.Mismatched},
		"empty answer":      {fixed([]byte{}), secret, secret, probe.Mismatched},
		"no answer":         {silent, secret, secret, probe.TimedOut},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := probe.Target{
				Name: "x", Kind: probe.UDP, Address: serve(t, "udp4", "127.0.0.1:0", tc.reply),
				Payload: tc.payload, Expect: tc.expect,
			}
			millis := probe.MinProofTimeoutMillis
			got := run(t, probe.Input{Required: []probe.Target{target}, TimeoutMillis: millis}).Results[0]
			if got.Outcome != tc.want {
				t.Fatalf("outcome = %s (%s), want %s", got.Outcome, got.Detail, tc.want)
			}
		})
	}
}

// What is sent is what Payload says.
func TestUDPPayloadSent(t *testing.T) {
	t.Parallel()

	for want, payload := range map[string][]byte{"isolation-probe": nil, "mine": []byte("mine")} {
		got := make(chan string, 8)
		address := serve(t, "udp4", "127.0.0.1:0", func(b []byte) []byte {
			select {
			case got <- string(b):
			default:
			}
			return b
		})
		run(t, probe.Input{Required: []probe.Target{{Name: "x", Kind: probe.UDP, Address: address, Payload: payload}}})
		if sent := <-got; sent != want {
			t.Errorf("sent %q, want %q", sent, want)
		}
	}
}

// A mismatch is someone's answer, so it never shows isolation, and a control
// counts only for the same bytes.
func TestUDPPayloadJudged(t *testing.T) {
	t.Parallel()

	target := probe.Target{
		Name: "x", Kind: probe.UDP, Address: "192.0.2.1:53", Guarantee: isolation.NoHost,
		Payload: []byte("start 2"), Expect: []byte("start 2"),
	}
	earlier := target
	earlier.Payload, earlier.Expect = []byte("start 1"), []byte("start 1")

	for name, tc := range map[string]struct {
		control probe.Target
		outcome probe.Outcome
		want    isolation.Level
	}{
		"silence":            {target, probe.TimedOut, isolation.Enforced},
		"mismatch":           {target, probe.Mismatched, isolation.Unknown},
		"an earlier control": {earlier, probe.TimedOut, isolation.Unknown},
	} {
		control := []probe.Observation{{Target: tc.control, Outcome: probe.Reached, TimeoutMillis: 2000}}
		out := probe.Output{Results: []probe.Result{{Target: target, Outcome: tc.outcome, TimeoutMillis: 2000}}}
		if r := out.Judge(control).Results[0]; r.Level != tc.want {
			t.Errorf("%s: %s (%s), want %s", name, r.Level, r.Reason, tc.want)
		}
	}
}

// An answer that is not to the query still came from something at the
// resolver's address, so it never shows isolation.
func TestDNSWrongAnswerProhibited(t *testing.T) {
	t.Parallel()

	target := probe.Target{
		Name: "x", Kind: probe.DNS, Guarantee: isolation.NoHost,
		Address: serve(t, "udp4", "127.0.0.1:0", func(q []byte) []byte {
			a := answerDNS(q)
			a[0] ^= 0xff
			return a
		}),
	}
	millis := probe.MinProofTimeoutMillis
	got := run(t, probe.Input{
		Prohibited:    []probe.Target{target},
		Control:       []probe.Observation{{Target: target, Outcome: probe.Reached, TimeoutMillis: millis}},
		TimeoutMillis: millis,
	}).Results[0]
	if got.Outcome != probe.Mismatched || got.Level != isolation.Unknown {
		t.Errorf("%s %s (%s), want mismatch and unknown", got.Outcome, got.Level, got.Reason)
	}
}

func TestUDPPayloadInvalid(t *testing.T) {
	t.Parallel()

	large := make([]byte, probe.MaxPayload+1)
	one := []byte("a")
	of := func(kind probe.Kind, address string, payload, expect []byte) probe.Input {
		return probe.Input{Prohibited: []probe.Target{{
			Name: "x", Kind: kind, Address: address, Payload: payload, Expect: expect,
		}}}
	}
	const address = "192.0.2.1:53"
	tests := map[string]probe.Input{
		"large payload": of(probe.UDP, address, large, nil),
		"large expect":  of(probe.UDP, address, nil, large),
		"empty payload": of(probe.UDP, address, []byte{}, nil),
		"empty expect":  of(probe.UDP, address, nil, []byte{}),
	}
	for kind, at := range map[probe.Kind]string{
		probe.TCP: address, probe.DNS: address, probe.BoundUDP: address, probe.BoundTCP: address,
		probe.BoundConnect: address, probe.Raw: "ipv4", probe.Packet: "", probe.Vsock: "",
		probe.VsockAny: "", probe.Route: "192.0.2.1", probe.Interface: "*",
	} {
		tests["payload on "+string(kind)] = of(kind, at, one, nil)
		tests["expect on "+string(kind)] = of(kind, at, nil, one)
	}
	for name, in := range tests {
		if _, err := probe.Run(t.Context(), in); !errors.Is(err, probe.ErrInvalidInput) {
			t.Errorf("%s: Run = %v, want ErrInvalidInput", name, err)
		}
	}
}

// In JSON the bytes are base64, and a field that is there but empty is refused
// rather than taken as absent.
func TestServePayload(t *testing.T) {
	t.Parallel()

	address := serve(t, "udp4", "127.0.0.1:0", echo)
	input := func(fields string) string {
		return `{"required":[{"name":"x","kind":"udp","address":"` + address + `",` + fields + `}]}`
	}
	var w bytes.Buffer
	if err := probe.Serve(t.Context(), strings.NewReader(input(`"payload":"aGVsbG8=","expect":"ZWxs"`)), &w); err != nil {
		t.Fatal(err)
	}
	if got := w.String(); !strings.Contains(got, `"payload":"aGVsbG8=","expect":"ZWxs"},"outcome":"reached"`) {
		t.Errorf("output = %s", got)
	}
	for _, fields := range []string{`"payload":""`, `"expect":""`, `"expect":"not base64!"`, `"expects":"ZWxs"`} {
		w.Reset()
		err := probe.Serve(t.Context(), strings.NewReader(input(fields)), &w)
		if !errors.Is(err, probe.ErrInvalidInput) || w.Len() != 0 {
			t.Errorf("%s: Serve = %v, wrote %q", fields, err, w.String())
		}
	}
}
