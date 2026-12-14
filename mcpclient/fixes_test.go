package mcpclient_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/mcpclient"
)

func TestDialContextLivesWithSession(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool()
	if _, err := p.Tools(t.Context(), "o", srv("s")); err != nil {
		t.Fatal(err)
	}
	dctx := *e.dialCtx.Load()
	if err := dctx.Err(); err != nil {
		t.Fatalf("Dial context ended while the session is open: %v", err)
	}
	if _, err := p.Call(t.Context(), "o", srv("s"), "echo", nil); err != nil {
		t.Fatal(err)
	}
	if err := dctx.Err(); err != nil {
		t.Fatalf("Dial context ended after a call: %v", err)
	}
	p.CloseWhere(func(mcpclient.Key) bool { return true })
	<-dctx.Done()
}

func TestDialContextEndsOnClose(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool()
	if _, err := p.Tools(t.Context(), "o", srv("s")); err != nil {
		t.Fatal(err)
	}
	dctx := *e.dialCtx.Load()
	p.Close()
	if dctx.Err() == nil {
		t.Fatal("Dial context still live after Close")
	}
}

func TestConnectTimeoutFollowsClock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gate = make(chan struct{}) // never opened: the dial ends with its context
	p := e.pool()
	errc := make(chan error, 1)
	go func() { _, err := p.Tools(t.Context(), "o", srv("s")); errc <- err }()
	<-e.dialing
	e.awaitTimers(1)
	e.clk.Advance(mcpclient.DefaultConnectTimeout)
	if err := <-errc; !errors.Is(err, mcpclient.ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if n := p.Sessions(); n != 0 {
		t.Fatalf("sessions = %d, want 0", n)
	}
}

func TestToolListDuplicates(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.dupTools = true
	p := e.pool(mcpclient.WithMaxTools(3))
	tools, err := p.Tools(t.Context(), "o", srv("s"))
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "dup" {
		t.Fatalf("tools = %+v, want one dup", tools)
	}
}

func TestConnectCanceledByCloseIsNotACallerCancel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		close func(*mcpclient.Pool)
		want  error
	}{
		{"CloseWhere", func(p *mcpclient.Pool) { p.CloseWhere(func(mcpclient.Key) bool { return true }) }, mcpclient.ErrUnavailable},
		{"Close", func(p *mcpclient.Pool) { p.Close() }, mcpclient.ErrClosed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.gate = make(chan struct{}) // never opened: the dial ends with its context
			p := e.pool()
			errc := make(chan error, 1)
			go func() { _, err := p.Tools(t.Context(), "o", srv("s")); errc <- err }()
			<-e.dialing
			tt.close(p)
			err := <-errc
			if !errors.Is(err, tt.want) || errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want %v and not context.Canceled", err, tt.want)
			}
		})
	}
}

func TestSlotLimitFollowsLatestSize(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.pool()
	s := srv("s")
	s.MaxConcurrent = 2
	for range 2 {
		go func() { _, _ = p.Call(t.Context(), "a", s, "hold", nil) }()
	}
	<-e.entered
	<-e.entered
	// A caller that now asks for one slot must not get past the two in use.
	s.MaxConcurrent = 1
	expired, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancel()
	if _, err := p.Call(expired, "b", s, "echo", nil); !errors.Is(err, mcpclient.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	close(e.release)
}

func TestUnknownToolDetailIsBounded(t *testing.T) {
	t.Parallel()
	p := newEnv(t).pool()
	_, err := p.Call(t.Context(), "o", srv("s"), strings.Repeat("a", 5000)+"\n\x1b[31m", nil)
	e, ok := errors.AsType[*mcpclient.Error](err)
	if !ok || !errors.Is(err, mcpclient.ErrUnknownTool) {
		t.Fatalf("err = %v, want ErrUnknownTool", err)
	}
	if len(e.Detail) > 200 || strings.ContainsAny(e.Detail, "\n\x1b") {
		t.Fatalf("detail = %q, want short and without control characters", e.Detail)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestLogsDropURLQueries(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	derr := errors.New(`Post "https://mcp.example.com/rpc?api_key=hunter2&x=1": dial failed`)
	e.dialErr.Store(&derr)
	var buf syncBuf
	p := e.pool(mcpclient.WithLogger(slog.New(slog.NewTextHandler(&buf, nil))))
	if _, err := p.Tools(t.Context(), "o", srv("s")); err == nil {
		t.Fatal("want an error")
	}
	got := buf.String()
	if strings.Contains(got, "hunter2") || !strings.Contains(got, "https://mcp.example.com/rpc?…") {
		t.Fatalf("log = %s", got)
	}
}
