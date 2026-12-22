package mcpserver_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpserver"
)

// lockedBuffer is a log sink the server's goroutines can share with the test.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// abortOnPanic does what a recover middleware does: a panic after the
// response has started becomes http.ErrAbortHandler, which net/http would
// catch on a real connection.
func abortOnPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recover() != nil {
				panic(http.ErrAbortHandler)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func panicBefore(http.ResponseWriter, *http.Request) { panic("boom") }

func panicAfter(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `{"partial":`)
	panic("boom")
}

func TestInProcessPanic(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		h    http.Handler
		opts []mcpserver.DispatchOption
		done bool // the call's context is canceled
		want string
		is   error
	}{
		{name: "before writing", h: http.HandlerFunc(panicBefore), want: "boom"},
		{name: "after writing", h: http.HandlerFunc(panicAfter), want: "boom"},
		{name: "abort handler", h: abortOnPanic(http.HandlerFunc(panicAfter)), want: http.ErrAbortHandler.Error()},
		{name: "canceled", h: http.HandlerFunc(panicBefore), done: true, want: "boom", is: context.Canceled},
		{
			name: "request hook", h: http.NotFoundHandler(), want: "hook",
			opts: []mcpserver.DispatchOption{mcpserver.WithRequestHook(func(*http.Request, mcpserver.Request) { panic("hook") })},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.done {
				cancel()
			}
			resp, err := mcpserver.InProcess(tt.h, tt.opts...).Do(ctx, mcpserver.Request{Method: http.MethodGet, Path: "/"})
			if err == nil || !strings.Contains(err.Error(), "panicked: "+tt.want) {
				t.Fatalf("err = %v, want a panic with %q", err, tt.want)
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, want it to match %v", err, tt.is)
			}
			if resp.Status != 0 || resp.Header != nil || resp.Body != nil || resp.Truncated {
				t.Errorf("response = %+v, want zero", resp)
			}
		})
	}
}

func TestServerHandlerPanic(t *testing.T) {
	t.Parallel()
	var logs lockedBuffer
	tools := []mcpserver.Tool{{Name: "boom", Method: http.MethodGet, Path: "/boom", Class: mcpserver.ClassRead}}
	srv, err := mcpserver.New(nil, tools, mcpserver.InProcess(abortOnPanic(http.HandlerFunc(panicAfter))),
		mcpserver.WithResource(mcpserver.Resource{URI: "app://boom", Name: "boom", Path: "/boom"}),
		mcpserver.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	cs := connect(t, srv.MCP())
	// Twice: the session must survive the first panic.
	for range 2 {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "boom"})
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError {
			t.Fatalf("result = %+v, want an error", res)
		}
	}
	if _, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "app://boom"}); err == nil {
		t.Error("the resource read succeeded")
	}
	for _, want := range []string{"level=ERROR", "tool=boom", "resource=app://boom", "stack=", "panicAfter"} {
		if got := logs.String(); !strings.Contains(got, want) {
			t.Errorf("log lacks %q:\n%s", want, got)
		}
	}
}
