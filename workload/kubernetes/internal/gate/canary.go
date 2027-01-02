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

// Probe is probe.Run, except that a prohibited UDP target with a Query sends
// that value as its datagram: a canary of the platform answers nothing else.
func Probe(ctx context.Context, in probe.Input) (probe.Output, error) {
	out, err := probe.Run(ctx, in)
	if err != nil {
		return out, fmt.Errorf("probe: %w", err)
	}
	timeout := time.Duration(in.TimeoutMillis) * time.Millisecond
	own := false
	for i := range out.Results {
		r := &out.Results[i]
		if r.Required || r.Target.Kind != probe.UDP || r.Target.Query == "" {
			continue
		}
		r.Outcome = ask(ctx, r.Target.Address, r.Target.Query, timeout)
		own = true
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
