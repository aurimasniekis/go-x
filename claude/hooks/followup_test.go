package hooks_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

const statusInput = `{"session_id":"s","model":{"display_name":"M"}}`

func TestStatusPanicGivesEmptyLine(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	s.OnStatusLine(func(context.Context, string, hooks.StatusSnapshot) string { panic("boom") })
	env := session(t, s, "s")
	var out bytes.Buffer
	if err := hooks.RunStatusLine(t.Context(), env, strings.NewReader(statusInput), &out, ""); err != nil {
		t.Fatalf("RunStatusLine: %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want empty", out.String())
	}
}

type panicFactory struct{}

func (panicFactory) NewMCPSession(context.Context, hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
	return panicFactory{}, nil
}

func (panicFactory) HandleMCP(context.Context, json.RawMessage) (json.RawMessage, error) {
	panic("boom")
}

func TestMCPPanicGivesRPCError(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	s.OnMCP("p", panicFactory{})
	reg, _ := s.Register("m")
	cl, _ := serve(t, s)
	r := bufio.NewReader(cl)
	handshake(t, cl, r, reg.Token, "p")
	_, _ = io.WriteString(cl, `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`+"\n")
	line, err := r.ReadString('\n')
	if err != nil || !strings.Contains(line, `"error"`) || !strings.Contains(line, `"id":7`) {
		t.Fatalf("reply = %q, %v", line, err)
	}
	if strings.Contains(line, "boom") {
		t.Errorf("panic value leaked: %q", line)
	}
}

type idleFactory struct{}

func (idleFactory) NewMCPSession(context.Context, hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
	return idleFactory{}, nil
}

func (idleFactory) HandleMCP(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}

func TestServeConnEndsWithContextOnIdleMCP(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	s.OnMCP("idle", idleFactory{})
	reg, _ := s.Register("m")
	ctx, cancel := context.WithCancel(t.Context())
	cl, sv := net.Pipe()
	t.Cleanup(func() { _ = cl.Close() })
	done := make(chan struct{})
	go func() { s.ServeConn(ctx, sv); close(done) }()
	handshake(t, cl, bufio.NewReader(cl), reg.Token, "idle")
	cancel()
	waitClosed(t, done, "ServeConn after ctx cancel")
}

func TestCleanDropsLineSeparators(t *testing.T) {
	t.Parallel()
	in := "{\"session_id\":\"s\",\"cwd\":\"/a\xe2\x80\xa8b\xe2\x80\xa9c\"}"
	got, ok := hooks.SanitizeStatus([]byte(in))
	if !ok || got.CWD != "/abc" {
		t.Errorf("got %q, %v", got.CWD, ok)
	}
}

func TestSanitizeStatusToleratesMistypedFields(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want hooks.StatusSnapshot
	}{
		{"float lines", `{"session_id":"s","cost":{"total_lines_added":1.0,"total_lines_removed":2.7}}`, hooks.StatusSnapshot{SessionID: "s", LinesAdded: 1, LinesRemoved: 2}},
		{"float duration", `{"session_id":"s","cost":{"total_duration_ms":1234.5}}`, hooks.StatusSnapshot{SessionID: "s", DurationMS: 1234}},
		{"model string", `{"session_id":"s","model":"x","cwd":"/w"}`, hooks.StatusSnapshot{SessionID: "s", CWD: "/w"}},
		{"huge int", `{"session_id":"s","cost":{"total_lines_added":1e30}}`, hooks.StatusSnapshot{SessionID: "s", LinesAdded: 1e9}},
		{"wrong types", `{"session_id":"s","cwd":5,"cost":"x"}`, hooks.StatusSnapshot{SessionID: "s"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := hooks.SanitizeStatus([]byte(tc.in))
			if !ok || got != tc.want {
				t.Errorf("got %+v, %v; want %+v", got, ok, tc.want)
			}
		})
	}
}

func TestZeroRegistrationEnv(t *testing.T) {
	t.Parallel()
	if _, err := (hooks.Registration{}).Env(); !errors.Is(err, hooks.ErrNotServing) {
		t.Errorf("Env: %v", err)
	}
	if _, _, err := (hooks.Registration{}).Settings("x"); !errors.Is(err, hooks.ErrNotServing) {
		t.Errorf("Settings: %v", err)
	}
}

func TestRunHookUnreadableInputWritesNothing(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	env := session(t, s, "s")
	var out bytes.Buffer
	big := strings.NewReader(strings.Repeat("x", 9<<20))
	if err := hooks.RunHook(t.Context(), env, big, &out); !errors.Is(err, hooks.ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want empty", out.String())
	}
}

func TestRunStatusLineFailingWrap(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	s.OnStatusLine(func(context.Context, string, hooks.StatusSnapshot) string { return "x" })
	env := session(t, s, "s")
	var out bytes.Buffer
	err := hooks.RunStatusLine(t.Context(), env, strings.NewReader(statusInput), &out, "exit 3")
	if err == nil || out.Len() != 0 {
		t.Errorf("err = %v, out = %q; want an error and no output", err, out.String())
	}
}

// flakyListener fails the first Accepts with a transient error, then
// yields the queued connection and blocks.
type flakyListener struct {
	mu    sync.Mutex
	fails int
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *flakyListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if l.fails > 0 {
		l.fails--
		l.mu.Unlock()
		return nil, &net.OpError{Op: "accept", Err: syscall.EMFILE}
	}
	l.mu.Unlock()
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *flakyListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *flakyListener) Addr() net.Addr { return pipeAddr{} }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "x" }

func TestServeRetriesTransientAcceptErrors(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	s.OnHook(hooks.HookStop, func(context.Context, string, hooks.HookInput) (hooks.HookOutput, error) {
		return hooks.HookOutput{}, nil
	})
	reg, _ := s.Register("s")
	l := &flakyListener{fails: 2, conns: make(chan net.Conn, 1), done: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- s.Serve(ctx, l) }()
	cl, sv := net.Pipe()
	defer func() { _ = cl.Close() }()
	l.conns <- sv
	hdr, _ := json.Marshal(map[string]string{"token": reg.Token, "kind": "hook"})
	go func() {
		_, _ = cl.Write(append(hdr, '\n'))
		_, _ = io.WriteString(cl, `{"hook_event_name":"Stop","session_id":"c"}`+"\n")
	}()
	line, err := bufio.NewReader(cl).ReadString('\n')
	if err != nil || !strings.Contains(line, `"ok":true`) {
		t.Fatalf("reply = %q, %v", line, err)
	}
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(waitFor):
		t.Fatal("Serve did not return")
	}
}

type slowFactory struct{}

func (slowFactory) NewMCPSession(context.Context, hooks.MCPSendFunc) (hooks.MCPSessionHandler, error) {
	return slowFactory{}, nil
}

func (slowFactory) HandleMCP(context.Context, json.RawMessage) (json.RawMessage, error) {
	time.Sleep(50 * time.Millisecond)
	return json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{}}`), nil
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// TestRelayMCPStdinEndsBeforeReply: over a half-closable connection, the
// reply to the last request still reaches stdout when stdin ends right
// after it was sent.
func TestRelayMCPStdinEndsBeforeReply(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	s.OnMCP("slow", slowFactory{})
	reg, _ := s.Register("m")
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan struct{})
	go func() { _ = s.Serve(ctx, l); close(served) }()
	defer func() { cancel(); <-served }()
	env := hooks.Env{Network: "tcp", Address: l.Addr().String(), Token: reg.Token}
	var out safeBuffer
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")
	if err := hooks.RelayMCP(ctx, env, "slow", in, &out); err != nil {
		t.Fatalf("RelayMCP: %v", err)
	}
	if got := out.String(); !strings.Contains(got, `"id":1`) {
		t.Errorf("stdout = %q, want the reply", got)
	}
}
