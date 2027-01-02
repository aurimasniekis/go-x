package gate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation/probe"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/seccomp"
)

// The roles of the binary.
const (
	RoleGate     = "gate"     // the start gate
	RoleControl  = "control"  // probe the targets from a Pod without the policy
	RoleServe    = "serve"    // answer TCP and UDP: the neighbor
	RoleCanary   = "canary"   // answer one value on the node's addresses
	RoleHold     = "hold"     // do nothing until stopped
	RoleAssemble = "assemble" // write the injected files
	RoleSeccomp  = "seccomp"  // write the seccomp profile for the nodes
)

// The variables of the binary.
const (
	ControlEnv = "GOX_CONTROL_INPUT" // the probe input of the control role
	UIDEnv     = "GOX_POD_UID"       // the UID of the gate's Pod
)

const maxFile = 1 << 20

var errUsage = errors.New("usage: podgate gate|control|serve|canary|hold|assemble|seccomp [flags]")

// Main runs the role named by args and returns the exit code.
func Main(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	err := run(ctx, args, getenv, stdout)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "podgate:", err)
		return 1
	}
	return 0
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	switch args[0] {
	case RoleSeccomp:
		arch := f.String("arch", runtime.GOARCH, "amd64 or arm64")
		if err := f.Parse(args[1:]); err != nil {
			return errUsage
		}
		content, err := seccomp.Profile(*arch)
		if err != nil {
			return err
		}
		_, err = stdout.Write(content)
		if err != nil {
			return fmt.Errorf("write: %w", err)
		}
		return nil
	case RoleGate:
		input := f.String("input", "", "input file")
		rounds := f.Int("rounds", 3, "clean rounds in a row")
		deadline := f.Duration("deadline", time.Minute, "time to get them")
		interval := f.Duration("interval", 500*time.Millisecond, "between rounds")
		if err := f.Parse(args[1:]); err != nil || *input == "" || *rounds < 1 {
			return errUsage
		}
		return Run(ctx, Config{
			Rounds: *rounds, Deadline: *deadline, Interval: *interval, UID: getenv(UIDEnv),
			Read:  func() (Input, bool, error) { return readInput(*input) },
			Probe: Probe, Now: time.Now, Sleep: sleep, Out: stdout, Interfaces: interfaces,
		})
	case RoleControl:
		interval := f.Duration("interval", 500*time.Millisecond, "between rounds")
		rounds := f.Int("rounds", 0, "number of rounds, 0 for no end")
		if err := f.Parse(args[1:]); err != nil {
			return errUsage
		}
		return control(ctx, getenv(ControlEnv), *rounds, *interval, stdout)
	case RoleServe:
		tcp := f.String("tcp", "", "TCP ports, such as 80,8000-8010")
		udp := f.String("udp", "", "UDP ports")
		if err := f.Parse(args[1:]); err != nil {
			return errUsage
		}
		return serve(ctx, *tcp, *udp, stdout)
	case RoleCanary:
		listen := f.String("listen", "", "addresses to listen on, such as 10.0.0.1,fd00::1")
		port := f.Int("port", 0, "port, 0 for a free one")
		value := f.String("value", ProbeDatagram, "the only datagram that is answered")
		if err := f.Parse(args[1:]); err != nil || *port < 0 || *port > 65535 {
			return errUsage
		}
		return canary(ctx, *listen, *port, *value, stdout)
	case RoleHold:
		<-ctx.Done()
		return nil
	case RoleAssemble:
		from := f.String("from", "", "directory of the chunks")
		to := f.String("to", "", "directory of the files")
		if err := f.Parse(args[1:]); err != nil || *from == "" || *to == "" {
			return errUsage
		}
		return Assemble(*from, *to)
	}
	return errUsage
}

// Round is a line of the control role.
type Round struct {
	Round  int          `json:"round"`
	Output probe.Output `json:"output"`
}

// control probes the targets again and again and prints every round.
func control(ctx context.Context, input string, rounds int, interval time.Duration, stdout io.Writer) error {
	var in probe.Input
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		return fmt.Errorf("control: %w", err)
	}
	for n := 1; ctx.Err() == nil; n++ {
		out, err := Probe(ctx, in)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			return fmt.Errorf("control: %w", err)
		}
		if err := json.NewEncoder(stdout).Encode(Round{Round: n, Output: out}); err != nil {
			return fmt.Errorf("control: %w", err)
		}
		if n == rounds {
			// Stay, so that the log stays readable while the Pod runs.
			<-ctx.Done()
			break
		}
		select {
		case <-time.After(interval):
		case <-ctx.Done():
		}
	}
	return nil //nolint:nilerr // stopped, which is how it ends
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stopped: %w", ctx.Err())
	}
}

// readInput reads the annotation file. A missing or empty file is no input
// yet.
func readInput(name string) (Input, bool, error) {
	f, err := os.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return Input{}, false, nil
	}
	if err != nil {
		return Input{}, false, fmt.Errorf("read the input: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return Input{}, false, fmt.Errorf("read the input: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return Input{}, false, nil
	}
	return ParseInput(data)
}

// interfaces names the network interfaces that are up, without the loopback. A
// kernel may show tunnel devices that are down in every network namespace.
func interfaces() ([]string, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list the interfaces: %w", err)
	}
	var names []string
	for _, i := range all {
		if i.Flags&net.FlagUp != 0 && i.Flags&net.FlagLoopback == 0 {
			names = append(names, i.Name)
		}
	}
	return names, nil
}

var errInputSize = errors.New("the input is too large")

// ParseInput reads an [Input] strictly.
func ParseInput(data []byte) (Input, bool, error) {
	if len(data) > maxFile {
		return Input{}, false, fmt.Errorf("%w: over %d bytes", errInputSize, maxFile)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var in Input
	if err := d.Decode(&in); err != nil {
		return Input{}, false, fmt.Errorf("the input: %w", err)
	}
	return in, true, nil
}

// ports reads a list such as "80,8000-8010".
func ports(list string) ([]int, error) {
	var all []int
	if list == "" {
		return nil, nil
	}
	for part := range strings.SplitSeq(list, ",") {
		from, to, ranged := strings.Cut(part, "-")
		if !ranged {
			to = from
		}
		a, err1 := strconv.Atoi(from)
		b, err2 := strconv.Atoi(to)
		if err1 != nil || err2 != nil || a < 1 || b > 65535 || a > b || len(all)+b-a+1 > 512 {
			return nil, fmt.Errorf("ports %q: %w", list, errUsage)
		}
		for p := a; p <= b; p++ {
			all = append(all, p)
		}
	}
	return all, nil
}

// answer is the reply to a datagram: a DNS query comes back marked as a
// response, anything else as it is.
func answer(datagram []byte) []byte {
	reply := bytes.Clone(datagram)
	if len(reply) >= 12 {
		reply[2] |= 0x80
	}
	return reply
}

// serve answers on the ports until ctx ends. Every connection and datagram is
// printed with its source, so that what arrived can be told.
func serve(ctx context.Context, tcp, udp string, out io.Writer) error {
	tp, err := ports(tcp)
	if err != nil {
		return err
	}
	up, err := ports(udp)
	if err != nil {
		return err
	}
	lines := make(chan string, 64)
	seen := func(network string, port int, from net.Addr, data []byte) {
		// The data tells senders apart whose address was translated.
		line, _ := json.Marshal(map[string]any{
			"network": network, "port": port, "peer": from.String(), "data": string(data[:min(len(data), 64)]),
		})
		select {
		case lines <- string(line):
		default:
		}
	}
	var lc net.ListenConfig
	var open []io.Closer
	defer func() {
		for _, c := range open {
			_ = c.Close()
		}
	}()
	for _, port := range tp {
		l, err := lc.Listen(ctx, "tcp", ":"+strconv.Itoa(port))
		if err != nil {
			return fmt.Errorf("listen: %w", err)
		}
		open = append(open, l)
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				seen("tcp", port, c.RemoteAddr(), nil)
				go func() {
					defer func() { _ = c.Close() }()
					first := make([]byte, 64)
					n, err := c.Read(first)
					if n > 0 {
						seen("tcp", port, c.RemoteAddr(), first[:n])
						if _, werr := c.Write(first[:n]); werr != nil {
							return
						}
					}
					if err == nil {
						_, _ = io.Copy(c, c)
					}
				}()
			}
		}()
	}
	for _, port := range up {
		// One socket per local address, so that the answer leaves from the
		// address that was asked.
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return fmt.Errorf("listen: %w", err)
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.IsLinkLocalUnicast() {
				continue
			}
			pc, err := lc.ListenPacket(ctx, "udp", net.JoinHostPort(n.IP.String(), strconv.Itoa(port)))
			if err != nil {
				return fmt.Errorf("listen: %w", err)
			}
			open = append(open, pc)
			go func() {
				buf := make([]byte, 1500)
				for {
					read, from, err := pc.ReadFrom(buf)
					if err != nil {
						return
					}
					seen("udp", port, from, buf[:read])
					_, _ = pc.WriteTo(answer(buf[:read]), from)
				}
			}()
		}
	}
	for {
		select {
		case line := <-lines:
			if _, err := fmt.Fprintln(out, line); err != nil {
				return fmt.Errorf("serve: %w", err)
			}
		case <-ctx.Done():
			return nil
		}
	}
}

// Manifest says how the injected files are put together from their chunks.
type Manifest struct {
	Files []File `json:"files"`
}

// File is one injected file.
type File struct {
	Name   string   `json:"name"`
	Mode   uint32   `json:"mode"`
	Size   int64    `json:"size"`
	SHA256 string   `json:"sha256"`
	Chunks []string `json:"chunks"`
}

// ManifestName is the file of the [Manifest] among the chunks.
const ManifestName = "manifest.json"

var errContent = errors.New("the file does not have the announced size and checksum")

// Assemble writes the files of the manifest in from into to, and checks them.
func Assemble(from, to string) error {
	data, err := os.ReadFile(filepath.Join(from, ManifestName))
	if err != nil {
		return fmt.Errorf("assemble: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("assemble: %w", err)
	}
	for _, f := range m.Files {
		if err := assemble(from, to, f); err != nil {
			return fmt.Errorf("assemble %s: %w", f.Name, err)
		}
	}
	return nil
}

func assemble(from, to string, f File) (err error) {
	if !filepath.IsLocal(f.Name) || filepath.Base(f.Name) != f.Name {
		return errContent
	}
	name := filepath.Join(to, f.Name)
	out, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	sum := sha256.New()
	var size int64
	for _, chunk := range f.Chunks {
		if !filepath.IsLocal(chunk) {
			return errContent
		}
		data, err := os.ReadFile(filepath.Join(from, chunk))
		if err != nil {
			return fmt.Errorf("chunk: %w", err)
		}
		if _, err := io.MultiWriter(out, sum).Write(data); err != nil {
			return fmt.Errorf("write: %w", err)
		}
		size += int64(len(data))
	}
	if size != f.Size || hex.EncodeToString(sum.Sum(nil)) != f.SHA256 {
		return errContent
	}
	// After writing, so that the umask does not apply.
	if err := out.Chmod(fs.FileMode(f.Mode) & fs.ModePerm); err != nil {
		return fmt.Errorf("mode: %w", err)
	}
	return nil
}
