package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/hostexec"
)

// CLI runs hc commands that have no API method: starting the core,
// updating hc, and the version. Interactive commands (hc attach, hc
// machine login) need a person at a terminal and are not offered; after
// "hc machine login" in a terminal, call Client.ConnectMachine.
//
// The zero CLI runs herdr-core from this machine's PATH (see
// DialCommand for the lookup). A CLI is a plain value, safe for
// concurrent use when its Host is.
type CLI struct {
	// Host is where hc runs; nil means this machine.
	Host *hostexec.Host
	// Path is the herdr-core (or hc) program; empty means look it up as
	// DialCommand does.
	Path string
	// Session sets HC_SESSION; empty leaves the environment's.
	Session string
	// Env adds "NAME=value" entries to each command's environment.
	Env []string
	// Unset removes variables from each command's environment.
	Unset []string
}

// UpdateRequest selects what Update installs.
type UpdateRequest struct {
	// From installs this herdr-core binary, a path on the host, instead
	// of downloading.
	From string
	// Version installs at least this release ("0.1.4"); nothing changes
	// when hc is already that or newer.
	Version string
	// Force allows an older version, or another protocol generation.
	Force bool
}

func (c CLI) host() *hostexec.Host {
	if c.Host == nil {
		return hostexec.Local()
	}
	return c.Host
}

// run runs hc with args and returns its standard output. A failure that
// hc reports as JSON on standard error is an *Error.
func (c CLI) run(ctx context.Context, asJSON bool, args ...string) ([]byte, error) {
	host := c.host()
	bin := c.Path
	if bin == "" {
		var err error
		if bin, err = findCore(ctx, host); err != nil {
			return nil, err
		}
	}
	if asJSON {
		args = append([]string{"--json"}, args...)
	}
	cmd := host.Command(bin, args...)
	cmd.Env = append(cmd.Env, c.Env...)
	if c.Session != "" {
		cmd.Env = append(cmd.Env, "HC_SESSION="+c.Session)
	}
	cmd.Unset = c.Unset
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	what := "hc " + strings.Join(args, " ")
	// Start and Wait apart: when Start fails, hostexec may still be
	// copying into the buffers, so they are not read.
	if err := cmd.Start(ctx); err != nil {
		return nil, fmt.Errorf("core: %s: %w", what, err)
	}
	if err := cmd.Wait(); err != nil {
		if e := cliError(what, stderr.Bytes()); e != nil {
			return nil, e
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 512 {
			msg = msg[len(msg)-512:]
		}
		if msg != "" {
			return nil, fmt.Errorf("core: %s: %w: %s", what, err, msg)
		}
		return nil, fmt.Errorf("core: %s: %w", what, err)
	}
	return stdout.Bytes(), nil
}

// cliError reads hc's JSON error report, the last line of stderr.
func cliError(what string, stderr []byte) *Error {
	lines := bytes.Split(bytes.TrimSpace(stderr), []byte("\n"))
	var body struct {
		Error *struct {
			Kind    ErrorKind `json:"kind"`
			Message string    `json:"message"`
			Hint    string    `json:"hint"`
		} `json:"error"`
	}
	if err := json.Unmarshal(lines[len(lines)-1], &body); err != nil || body.Error == nil {
		return nil //nolint:nilerr // stderr that is not hc's JSON report is not an *Error; the caller reports it as text
	}
	return &Error{Method: what, Kind: body.Error.Kind, Message: body.Error.Message, Hint: body.Error.Hint}
}

// StartServer starts the session's core with this command's environment
// if it is not running ("hc server start"), and returns its status. On
// macOS hc starts it as a one-shot launchd job; it keeps running after
// the command.
//
// Errors: an *Error for hc's own failures (Method is the command line);
// an error wrapping hostexec.ErrNotFound when hc is not installed;
// ErrProtocol for output that is not a status; host errors.
func (c CLI) StartServer(ctx context.Context) (*ServerStatus, error) {
	out, err := c.run(ctx, true, "server", "start")
	if err != nil {
		return nil, err
	}
	var s ServerStatus
	if err := json.Unmarshal(out, &s); err != nil {
		return nil, fmt.Errorf("core: hc server start: %w: %w", ErrProtocol, err)
	}
	return &s, nil
}

// StopServer stops the session's core and waits for it to exit ("hc
// server stop"). It reports whether a core was running; it never starts
// one.
//
// Errors: as StartServer.
func (c CLI) StopServer(ctx context.Context) (bool, error) {
	out, err := c.run(ctx, true, "server", "stop")
	if err != nil {
		return false, err
	}
	var r stopResult
	if err := json.Unmarshal(out, &r); err != nil {
		return false, fmt.Errorf("core: hc server stop: %w: %w", ErrProtocol, err)
	}
	return r.Stopped, nil
}

// Update installs a herdr-core release, or the binary at From, and
// restarts the running core onto it ("hc update"). It returns hc's JSON
// report. Without From it downloads from the herdr-core releases.
//
// Errors: as StartServer; ErrInvalid for From together with Version.
func (c CLI) Update(ctx context.Context, req UpdateRequest) (json.RawMessage, error) {
	if req.From != "" && req.Version != "" {
		return nil, fmt.Errorf("core: hc update: %w: From and Version together", ErrInvalid)
	}
	args := []string{"update"}
	if req.From != "" {
		args = append(args, "--from", req.From)
	}
	if req.Version != "" {
		args = append(args, "--version", req.Version)
	}
	if req.Force {
		args = append(args, "--force")
	}
	return c.runJSON(ctx, args...)
}

// UpdateMachine updates hc on a machine the core added and reconnects
// it ("hc machine update NAME"). It returns hc's JSON report.
//
// Errors: as StartServer.
func (c CLI) UpdateMachine(ctx context.Context, name string) (json.RawMessage, error) {
	if name == "" || strings.HasPrefix(name, "-") {
		return nil, fmt.Errorf("core: hc machine update: %w: machine %q", ErrInvalid, name)
	}
	return c.runJSON(ctx, "machine", "update", name)
}

func (c CLI) runJSON(ctx context.Context, args ...string) (json.RawMessage, error) {
	out, err := c.run(ctx, true, args...)
	if err != nil {
		return nil, err
	}
	out = bytes.TrimSpace(out)
	if !json.Valid(out) {
		return nil, fmt.Errorf("core: hc %s: %w: output is not JSON", strings.Join(args, " "), ErrProtocol)
	}
	return json.RawMessage(out), nil
}

// Version returns the installed hc's version ("hc --version"), such as
// "0.1.23".
//
// Errors: as StartServer.
func (c CLI) Version(ctx context.Context) (string, error) {
	out, err := c.run(ctx, false, "--version")
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 {
		return "", fmt.Errorf("core: hc --version: %w: %q", ErrProtocol, bytes.TrimSpace(out))
	}
	return fields[1], nil
}
