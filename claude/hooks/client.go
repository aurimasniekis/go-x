package hooks

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Environment variables that carry a registration to a child process.
const (
	// EnvAddr holds the server address as "network:address", for example
	// "unix:/run/app/hooks.sock".
	EnvAddr = "CLAUDE_HOOKS_ADDR"
	// EnvToken holds the session token. Treat it as a secret.
	EnvToken = "CLAUDE_HOOKS_TOKEN"
)

const (
	defaultDialTimeout = 5 * time.Second
	maxStdin           = 8 << 20
)

// DialFunc connects to the server. It is the hook for dialing through
// something other than the local network stack, such as a remote host's
// Unix socket.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Env tells a command how to reach its server. Read it from the process
// environment with [EnvFromOS].
type Env struct {
	// Network and Address locate the server, such as "unix" and a path.
	Network, Address string
	// Token authenticates the session.
	Token string
	// DialTimeout bounds the connection attempt; zero means 5 seconds.
	DialTimeout time.Duration
	// Dial replaces the default net.Dialer; nil uses it.
	Dial DialFunc
}

// EnvFromOS reads the registration from the environment variables
// [EnvAddr] and [EnvToken]. It returns [ErrNoEnv] when either is missing
// or the address has no "network:" prefix.
func EnvFromOS() (Env, error) { return EnvFromLookup(os.LookupEnv) }

// EnvFromLookup is [EnvFromOS] with a custom lookup, for tests and for
// environments that are not the process's own.
func EnvFromLookup(lookup func(string) (string, bool)) (Env, error) {
	addr, _ := lookup(EnvAddr)
	token, _ := lookup(EnvToken)
	network, address, ok := strings.Cut(addr, ":")
	if !ok || network == "" || address == "" || token == "" {
		return Env{}, ErrNoEnv
	}
	return Env{Network: network, Address: address, Token: token}, nil
}

// connect dials the server.
func (e Env) connect(ctx context.Context) (net.Conn, error) {
	if e.Network == "" || e.Address == "" || e.Token == "" {
		return nil, ErrNoEnv
	}
	d := e.DialTimeout
	if d <= 0 {
		d = defaultDialTimeout
	}
	dctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	dial := e.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	c, err := dial(dctx, e.Network, e.Address)
	if err != nil {
		return nil, fmt.Errorf("hooks: dial: %w", err)
	}
	return c, nil
}

// call sends one request and reads the reply. ctx cancellation closes the
// connection.
func (e Env) call(ctx context.Context, req request, payload []byte) (response, error) {
	c, err := e.connect(ctx)
	if err != nil {
		return response{}, err
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	req.Token = e.Token
	var compact bytes.Buffer
	if err := json.Compact(&compact, payload); err != nil {
		return response{}, fmt.Errorf("%w: payload: %w", ErrMalformed, err)
	}
	if err := writeLine(c, req); err != nil {
		return response{}, fmt.Errorf("hooks: send: %w", ctxErr(ctx, err))
	}
	// The payload goes out beside the read: a server that refuses the token
	// answers without consuming it, and neither side may wait on the other.
	go func() { _ = writeRaw(c, compact.Bytes()) }()
	return readResponse(ctx, bufio.NewReader(c))
}

func readResponse(ctx context.Context, r *bufio.Reader) (response, error) {
	line, err := readLine(r)
	if err != nil {
		return response{}, fmt.Errorf("hooks: receive: %w", ctxErr(ctx, err))
	}
	var resp response
	if err := json.Unmarshal(line, &resp); err != nil {
		return response{}, fmt.Errorf("%w: reply: %w", ErrMalformed, err)
	}
	if resp.Code == codeUnauthorized {
		return resp, ErrUnauthorized
	}
	if !resp.OK {
		return resp, fmt.Errorf("%w: %s", ErrServer, resp.Error)
	}
	return resp, nil
}

// ctxErr prefers the context's error over the I/O error its cancellation
// caused.
func ctxErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("hooks: %w", ctx.Err())
	}
	return err
}

// RunHook is the body of a hook command: it reads Claude Code's hook input
// from stdin, relays it to the server, and writes the server's answer to
// stdout.
//
// It fails safe. When the server cannot be reached, refuses the token or
// fails, the hook does not break Claude: RunHook returns the error and
// writes nothing, so the command should log it and exit 0. A
// PermissionRequest fails closed instead: RunHook writes a deny
// ([DenyPermission]) and returns nil. A hook that Claude would block on
// (exit code 2) is never produced.
//
// The deny covers failures to reach or use the server. Input that RunHook
// cannot read (a read error, more than 8 MiB, invalid JSON) returns the
// error without a deny even for a PermissionRequest, because the event is
// not known yet; Claude Code then falls back to its own permission
// dialog, which is not an allow.
func RunHook(ctx context.Context, env Env, stdin io.Reader, stdout io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(stdin, maxStdin+1))
	if err != nil {
		return fmt.Errorf("hooks: read input: %w", err)
	}
	if len(raw) > maxStdin {
		return fmt.Errorf("hooks: input: %w", ErrTooLarge)
	}
	if !json.Valid(raw) {
		return fmt.Errorf("%w: hook input is not JSON", ErrMalformed)
	}
	var head struct {
		Event HookEvent `json:"hook_event_name"`
	}
	_ = json.Unmarshal(raw, &head)
	closed := head.Event == HookPermissionRequest

	resp, err := env.call(ctx, request{Kind: kindHook}, raw)
	if err != nil {
		if closed {
			return writeJSON(stdout, DenyPermission("permission relay unavailable"))
		}
		return err
	}
	if len(resp.Output) == 0 || string(resp.Output) == "null" || string(resp.Output) == "{}" {
		return nil
	}
	return writeRaw(stdout, resp.Output)
}

func writeJSON(w io.Writer, v any) error { return writeLine(w, v) }

// RunStatusLine is the body of a status line command. It reads Claude
// Code's status JSON from stdin, reports it to the server, and prints one
// line.
//
// When wrap is empty the line is the text the server's status function
// returned. When wrap is a shell command (the status line the user had
// before), it runs with the same stdin and its output is printed instead,
// while the server still sees the snapshot. A server failure never
// suppresses the wrapped output; without wrap it prints nothing and
// returns the error.
func RunStatusLine(ctx context.Context, env Env, stdin io.Reader, stdout io.Writer, wrap string) error {
	raw, err := io.ReadAll(io.LimitReader(stdin, maxStdin+1))
	if err != nil {
		return fmt.Errorf("hooks: read input: %w", err)
	}
	if len(raw) > maxStdin {
		return fmt.Errorf("hooks: input: %w", ErrTooLarge)
	}
	var resp response
	callErr := fmt.Errorf("%w: status input is not JSON", ErrMalformed)
	if json.Valid(raw) {
		resp, callErr = env.call(ctx, request{Kind: kindStatus}, raw)
	}
	if wrap == "" {
		if callErr != nil {
			return callErr
		}
		return writeText(stdout, resp.Text)
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", wrap)
	cmd.Stdin = strings.NewReader(string(raw))
	cmd.Stderr = io.Discard
	out, err := cmd.Output()
	if err != nil {
		return errors.Join(callErr, fmt.Errorf("hooks: wrapped status line: %w", err))
	}
	if _, err := stdout.Write(out); err != nil {
		return fmt.Errorf("hooks: write: %w", err)
	}
	return nil
}

func writeText(w io.Writer, s string) error {
	if s == "" {
		return nil
	}
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	if _, err := io.WriteString(w, s); err != nil {
		return fmt.Errorf("hooks: write: %w", err)
	}
	return nil
}

// RelayMCP is the body of an MCP stdio server command: it connects to the
// server's in-process MCP server name and copies newline-delimited
// JSON-RPC between stdin/stdout and the connection until stdin ends, the
// server closes the connection or ctx ends. It returns nil on a clean end
// of input and [ErrUnauthorized] or an error wrapping [ErrServer] when the
// server refuses.
//
// RelayMCP is harness-neutral: it never looks at who is on the other end
// of stdin and stdout, so any stdio MCP client (Claude Code, Codex, an
// editor, a script) can use it. Only [EnvAddr] and [EnvToken] are named
// after Claude; a command that gets its registration some other way builds
// an [Env] directly.
func RelayMCP(ctx context.Context, env Env, name string, stdin io.Reader, stdout io.Writer) error {
	c, err := env.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	if err := writeLine(c, request{Token: env.Token, Kind: kindMCP, Name: name}); err != nil {
		return fmt.Errorf("hooks: send: %w", ctxErr(ctx, err))
	}
	r := bufio.NewReader(c)
	if _, err := readResponse(ctx, r); err != nil {
		return err
	}
	type result struct {
		fromStdin bool
		err       error
	}
	done := make(chan result, 2)
	go func() { // stdin -> server
		_, err := io.Copy(c, stdin)
		if cw, ok := c.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- result{true, err}
	}()
	go func() { // server -> stdout
		_, err := io.Copy(stdout, r)
		done <- result{false, err}
	}()
	_, canHalfClose := c.(interface{ CloseWrite() error })
	first := <-done
	err = first.err
	stdoutDone := !first.fromStdin
	if first.fromStdin && err == nil && canHalfClose {
		// stdin ended: the server sees the half-close, finishes the
		// in-flight replies and closes, which ends the second copy.
		second := <-done
		stdoutDone = true
		if second.err != nil {
			err = second.err
		}
	}
	_ = c.Close()
	if !stdoutDone {
		// Wait for the server -> stdout copy so nothing writes to stdout
		// after RelayMCP returns. The stdin copy is not awaited: a read
		// blocked on stdin cannot be interrupted.
		<-done
	}
	if ctx.Err() != nil {
		return fmt.Errorf("hooks: relay: %w", ctx.Err())
	}
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("hooks: relay: %w", err)
	}
	return nil
}
