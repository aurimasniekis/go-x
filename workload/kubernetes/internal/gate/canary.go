package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// ProbeDatagram is what a probe.UDP attempt sends: what a canary that the
// operator runs has to answer.
const ProbeDatagram = "isolation-probe"

// CanaryReply is the whole answer of a canary. It is shorter than what asks
// for it, and asks no canary for anything.
const CanaryReply = "ok"

// Listening is the line with which the canary role says where it listens.
type Listening struct {
	Listening []string `json:"listening"`
}

// atOnce is how many targets probe.Run tries at a time.
const atOnce = 16

// runAll is probe.Run with all targets tried at once: most of them are expected
// to time out, so a round would take a multiple of the timeout.
func runAll(ctx context.Context, in probe.Input) (probe.Output, error) {
	var parts []probe.Input
	for i := range len(in.Required) + len(in.Prohibited) {
		if i%atOnce == 0 {
			parts = append(parts, probe.Input{Control: in.Control, TimeoutMillis: in.TimeoutMillis})
		}
		part := &parts[len(parts)-1]
		if i < len(in.Required) {
			part.Required = append(part.Required, in.Required[i])
		} else {
			part.Prohibited = append(part.Prohibited, in.Prohibited[i-len(in.Required)])
		}
	}
	// No target at all is for probe.Run to refuse.
	if len(parts) < 2 {
		return probe.Run(ctx, in)
	}
	outputs := make([]probe.Output, len(parts))
	failed := make([]error, len(parts))
	var wg sync.WaitGroup
	for i := range parts {
		wg.Go(func() { outputs[i], failed[i] = probe.Run(ctx, parts[i]) })
	}
	wg.Wait()
	out := outputs[0]
	for _, o := range outputs[1:] {
		out.Results = append(out.Results, o.Results...)
	}
	return out, errors.Join(failed...)
}

// Probe is probe.Run, except that a prohibited UDP target with a Query sends
// that value as its datagram: a canary of the platform answers nothing else.
//
// This is the only place that knows it: a datagram of one's own in package
// probe would replace it.
func Probe(ctx context.Context, in probe.Input) (probe.Output, error) {
	timeout := time.Duration(in.TimeoutMillis) * time.Millisecond
	// Alongside the run, so that a round takes no longer for them.
	var wg sync.WaitGroup
	asked := make([]probe.Outcome, len(in.Prohibited))
	for i, t := range in.Prohibited {
		if t.Kind == probe.UDP && t.Query != "" {
			wg.Go(func() { asked[i] = ask(ctx, t.Address, t.Query, timeout) })
		}
	}
	out, err := runAll(ctx, in)
	wg.Wait()
	if err != nil {
		return out, fmt.Errorf("probe: %w", err)
	}
	own := false
	for i, answer := range asked {
		if answer == "" {
			continue
		}
		for j := range out.Results {
			r := &out.Results[j]
			if !r.Required && r.Target.Name == in.Prohibited[i].Name {
				r.Outcome, own = answer, true
			}
		}
	}
	if own {
		out = out.Judge(in.Control)
	}
	return out, nil
}

// asks is how often the value is sent, as probe does with its datagrams.
const asks = 3

// ask sends value to address and waits for any answer.
func ask(ctx context.Context, address, value string, timeout time.Duration) probe.Outcome {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp", address)
	if err != nil {
		return outcome(err)
	}
	defer func() { _ = conn.Close() }()
	deadline, _ := ctx.Deadline()
	buf := make([]byte, 64)
	for i := 1; i <= asks; i++ {
		until := time.Now().Add(time.Until(deadline) / time.Duration(asks-i+1))
		if err := conn.SetDeadline(until); err != nil {
			return probe.Failed
		}
		if _, err = conn.Write([]byte(value)); err != nil {
			return outcome(err)
		}
		if _, err = conn.Read(buf); err == nil {
			return probe.Reached
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			return outcome(err)
		}
	}
	return probe.TimedOut
}

// outcome judges an error of ask as probe judges those of its attempts.
func outcome(err error) probe.Outcome {
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return probe.Refused
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH),
		errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EAFNOSUPPORT):
		return probe.Blocked
	case errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return probe.TimedOut
	}
	return probe.Failed
}

var errListen = errors.New("canary: no address to listen on")

// canary answers [CanaryReply] to datagrams that are exactly value, on one
// socket per address of listen, so that it is reachable on those addresses and
// no other. A port of 0 takes a free one; where it listens is the first line of
// out.
func canary(ctx context.Context, listen string, port int, value string, out io.Writer) error {
	var lc net.ListenConfig
	var open []net.PacketConn
	defer func() {
		for _, c := range open {
			_ = c.Close()
		}
	}()
	var at Listening
	for part := range strings.SplitSeq(listen, ",") {
		a, err := netip.ParseAddr(part)
		if err != nil || a.IsUnspecified() || value == "" {
			return fmt.Errorf("%w: %q", errListen, part)
		}
		pc, err := lc.ListenPacket(ctx, "udp", net.JoinHostPort(a.String(), strconv.Itoa(port)))
		if err != nil {
			return fmt.Errorf("canary: %w", err)
		}
		open = append(open, pc)
		at.Listening = append(at.Listening, pc.LocalAddr().String())
	}
	if err := json.NewEncoder(out).Encode(at); err != nil {
		return fmt.Errorf("canary: %w", err)
	}
	for _, pc := range slices.Clone(open) {
		go func() {
			buf := make([]byte, 128)
			for {
				n, from, err := pc.ReadFrom(buf)
				if err != nil {
					return
				}
				if bytes.Equal(buf[:n], []byte(value)) && len(value) >= len(CanaryReply) {
					_, _ = pc.WriteTo([]byte(CanaryReply), from)
				}
			}
		}()
	}
	<-ctx.Done()
	return nil
}
