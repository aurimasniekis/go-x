// Package roles is what the bootstrap binary does, with everything it takes
// from its process given to it.
package roles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/identity"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// Process is what a role takes from the process it runs in.
type Process struct {
	Args    []string // without the name of the program
	Environ []string
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	// Exec replaces the process, as syscall.Exec does.
	Exec func(path string, argv, env []string) error
	// Relay runs the relay, as relay.Run does.
	Relay func(ctx context.Context, c relay.ClientConfig) error
}

var (
	errUsage   = errors.New("usage: bootstrap [exec|hold|probe|relay|pipe|version] [flags] [--] [command...]")
	errNoExec  = errors.New("no command")
	errNoToken = errors.New("no usable token in the token file")
	errNoProbe = errors.New("the probe input has no targets")
)

// Main runs the role that the arguments name and returns the exit code. The
// exec role returns only when it could not replace the process.
func Main(ctx context.Context, p Process) int {
	role, args := "exec", p.Args
	if len(args) > 0 {
		switch args[0] {
		case "exec", "hold", "probe", "relay", "pipe", "version":
			role, args = args[0], args[1:]
		}
	}
	switch role {
	case "hold":
		return p.hold(ctx, args)
	case "probe":
		return p.probe(ctx, args)
	case "relay":
		return p.relay(ctx, args)
	case "pipe":
		return p.pipe(ctx, args)
	case "version":
		return p.version(args)
	default:
		return p.exec(args)
	}
}

// fail writes an error and returns code. A message never holds the value of a
// variable or a token.
func (p Process) fail(code int, err error) int {
	_, _ = fmt.Fprintln(p.Stderr, "bootstrap:", err)
	return code
}

// flags reads the leading flags that names allows, each with a value, and
// returns the rest. "--" ends the flags.
func flags(args []string, names ...string) (map[string]string, []string, error) {
	values := map[string]string{}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if args[0] == "--" {
			return values, args[1:], nil
		}
		name, value, inline := strings.Cut(args[0], "=")
		known := false
		for _, n := range names {
			known = known || name == n
		}
		if !known {
			return nil, nil, fmt.Errorf("unknown flag %q; %w", name, errUsage)
		}
		args = args[1:]
		if !inline {
			if len(args) == 0 {
				return nil, nil, fmt.Errorf("%s needs a value; %w", name, errUsage)
			}
			value, args = args[0], args[1:]
		}
		values[name] = value
	}
	return values, args, nil
}

// onlyFlags is flags for a role without arguments.
func onlyFlags(args []string, names ...string) (map[string]string, error) {
	values, rest, err := flags(args, names...)
	if err == nil && len(rest) > 0 {
		err = errUsage
	}
	return values, err
}

func configDir(values map[string]string) string {
	if dir, ok := values["--config"]; ok {
		return dir
	}
	return bootstrap.DefaultConfigDir
}

// readFile reads at most limit bytes of the file name, and one more to show
// that there is more.
func readFile(name string, limit int64) (content []byte, err error) {
	// A pipe or a device in place of a file must not block or never end.
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	content, err = io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	return content, nil
}

// below returns name, or fallback, below dir unless it is absolute.
func below(dir, name, fallback string) string {
	if name == "" {
		name = fallback
	}
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(dir, name)
}

func (p Process) hold(ctx context.Context, args []string) int {
	if _, err := onlyFlags(args); err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// Only now do the signals stop it in order, also as process 1.
	_, _ = fmt.Fprintln(p.Stderr, "bootstrap: holding")
	<-ctx.Done()
	return 0
}

// probe installs no handler for signals: one would not interrupt the read of
// the input.
func (p Process) probe(ctx context.Context, args []string) (code int) {
	values, err := onlyFlags(args, "--input")
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	in := p.Stdin
	if name, ok := values["--input"]; ok {
		f, err := os.Open(name)
		if err != nil {
			return p.fail(bootstrap.ExitError, err)
		}
		defer func() {
			if err := f.Close(); err != nil {
				code = p.fail(bootstrap.ExitError, err)
			}
		}()
		in = f
	}
	var output bytes.Buffer
	if err := probe.Serve(ctx, in, &output); err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	// Without targets nothing was checked: that must not look like success.
	var result probe.Output
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	if len(result.Results) == 0 {
		return p.fail(bootstrap.ExitError, errNoProbe)
	}
	if _, err := p.Stdout.Write(output.Bytes()); err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	return 0
}

func (p Process) version(args []string) int {
	if _, err := onlyFlags(args); err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	info, _ := debug.ReadBuildInfo()
	err := json.NewEncoder(p.Stdout).Encode(struct {
		Version  string `json:"version"`
		Protocol int    `json:"protocol"`
		OS       string `json:"os"`
		Arch     string `json:"arch"`
		// Marker is what [bootstrap.Verify] looks for in the file.
		Marker string `json:"marker"`
	}{identity.Version(info), bootstrap.Protocol, runtime.GOOS, runtime.GOARCH, identity.Marker})
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	return 0
}
