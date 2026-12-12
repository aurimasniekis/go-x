package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

func TestHandshake(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		hello    fakecore.Hello
		wantErr  error
		wantKind core.ErrorKind
	}{
		{name: "ok", hello: fakecore.Hello{}},
		{
			name:     "generation refused",
			hello:    fakecore.Hello{Error: &fakecore.RPCError{Kind: "unsupported_generation", Message: "protocol generation 1 not supported"}},
			wantKind: core.KindUnsupportedGeneration,
		},
		{name: "not framed", hello: fakecore.Hello{NotFramed: true}, wantErr: core.ErrProtocol},
		{name: "other generation", hello: fakecore.Hello{Generation: 2}, wantErr: core.ErrProtocol},
		{name: "garbage", hello: fakecore.Hello{Raw: "not json\n"}, wantErr: core.ErrProtocol},
		{name: "bad result", hello: fakecore.Hello{Raw: `{"jsonrpc":"2.0","id":0,"result":[1]}` + "\n"}, wantErr: core.ErrProtocol},
		{name: "hangs up", hello: fakecore.Hello{Raw: "{"}, wantErr: core.ErrConnectionLost},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			conn, fake := fakecore.Pipe(tt.hello, nil)
			c, err := core.NewClient(t.Context(), conn)
			if tt.wantErr == nil && tt.wantKind == "" {
				if err != nil {
					t.Fatal(err)
				}
				h := c.Hello()
				if h.Version != "0.1.23" || h.Core.Name != "fake" || !c.Supports("attach") || !c.HasMethod("terminal.run") {
					t.Fatalf("hello = %+v", h)
				}
				if c.Supports("nope") || c.HasMethod("nope") {
					t.Fatal("unknown feature or method reported")
				}
				mustJSON(t, <-fake.HelloParams, `{"framed":true,"generation":1}`)
				if err := c.Close(); err != nil {
					t.Fatal(err)
				}
				<-fake.Done()
				return
			}
			if err == nil {
				t.Fatal("NewClient succeeded")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantKind != "" && core.KindOf(err) != tt.wantKind {
				t.Fatalf("kind = %q (%v)", core.KindOf(err), err)
			}
			<-fake.Done()
		})
	}
}

func TestHandshakeContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	conn, fake := fakecore.Pipe(fakecore.Hello{}, nil)
	if _, err := core.NewClient(ctx, conn); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	<-fake.Done()

	synctest.Test(t, func(t *testing.T) {
		client, server := netPipe()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		go func() { _, _ = io.Copy(io.Discard, server) }() // never answers
		_, err := core.NewClient(ctx, client)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
		_ = server.Close()
	})
}

func TestCallResultsAndErrors(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	go func() {
		for r := range fake.Requests() {
			switch r.Method {
			case "ok":
				_ = fake.Reply(r, map[string]int{"n": 7})
			case "fail":
				_ = fake.ReplyError(r, fakecore.RPCError{Kind: "not_found", Message: "no terminal t9", Hint: "see hc ls"})
			case "bad":
				_ = fake.Reply(r, "string")
			}
		}
	}()
	var got struct{ N int }
	if err := c.Call(t.Context(), "ok", map[string]string{"a": "b"}, &got); err != nil || got.N != 7 {
		t.Fatalf("ok: %v %+v", err, got)
	}
	if err := c.Call(t.Context(), "ok", nil, nil); err != nil {
		t.Fatalf("nil result: %v", err)
	}
	err := c.Call(t.Context(), "fail", nil, nil)
	var e *core.Error
	if !errors.As(err, &e) || e.Kind != core.KindNotFound || e.Method != "fail" || e.Hint != "see hc ls" || e.Code != -32000 {
		t.Fatalf("fail: %#v", err)
	}
	if err := c.Call(t.Context(), "bad", nil, &got); !errors.Is(err, core.ErrProtocol) {
		t.Fatalf("bad: %v", err)
	}
	if err := c.Call(t.Context(), "ok", func() {}, nil); err == nil {
		t.Fatal("unencodable params accepted")
	}
}

func TestConcurrentCallsOutOfOrder(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	const n = 64
	go func() {
		var held []fakecore.Request
		for r := range fake.Requests() {
			held = append(held, r)
			if len(held) == n {
				for _, r := range slices.Backward(held) {
					var p struct{ I int }
					_ = json.Unmarshal(r.Params, &p)
					_ = fake.Reply(r, map[string]int{"i": p.I})
				}
				held = nil
			}
		}
	}()
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			var got struct{ I int }
			if err := c.Call(t.Context(), "echo", map[string]int{"i": i}, &got); err != nil {
				t.Error(err)
				return
			}
			if got.I != i {
				t.Errorf("call %d got %d", i, got.I)
			}
		})
	}
	wg.Wait()
}

func TestCancelSendsCancelRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, fake := fakecore.Pipe(fakecore.Hello{}, nil)
		c, err := core.NewClient(t.Context(), conn)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		errc := make(chan error, 1)
		go func() { errc <- c.Call(ctx, "terminal.wait", map[string]string{"terminal": "t1"}, nil) }()
		call := <-fake.Requests()
		if err := <-errc; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
		cancelReq := <-fake.Requests()
		if cancelReq.Method != "$/cancelRequest" {
			t.Fatalf("method = %q", cancelReq.Method)
		}
		mustJSON(t, cancelReq.Params, `{"id":`+string(call.ID)+`}`)
		// A late reply is dropped; the connection keeps working.
		_ = fake.Reply(call, map[string]any{})
		go func() {
			r := <-fake.Requests()
			_ = fake.Reply(r, 1)
		}()
		var n int
		if err := c.Call(t.Context(), "x", nil, &n); err != nil || n != 1 {
			t.Fatalf("after cancel: %v %d", err, n)
		}
		_ = c.Close()
		<-fake.Done()
	})
}

func TestConnectionLoss(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	errc := make(chan error, 1)
	go func() { errc <- c.Call(t.Context(), "terminal.wait", nil, nil) }()
	next(t, fake)
	_ = fake.Close()
	err := <-errc
	if !errors.Is(err, core.ErrConnectionLost) {
		t.Fatalf("err = %v", err)
	}
	<-c.Done()
	if !errors.Is(c.Err(), core.ErrConnectionLost) {
		t.Fatalf("Err = %v", c.Err())
	}
	if err := c.Call(t.Context(), "x", nil, nil); !errors.Is(err, core.ErrConnectionLost) {
		t.Fatalf("after loss: %v", err)
	}
}

func TestCloseIdempotent(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	errc := make(chan error, 1)
	go func() { errc <- c.Call(t.Context(), "terminal.wait", nil, nil) }()
	next(t, fake)
	if c.Err() != nil {
		t.Fatalf("Err before close = %v", c.Err())
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := <-errc; !errors.Is(err, core.ErrClosed) {
		t.Fatalf("pending = %v", err)
	}
	if !errors.Is(c.Err(), core.ErrClosed) {
		t.Fatalf("Err = %v", c.Err())
	}
	if err := c.Call(t.Context(), "x", nil, nil); !errors.Is(err, core.ErrClosed) {
		t.Fatalf("after close: %v", err)
	}
}

func TestIgnoresStrayMessages(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, replyWith("ping", "pong", nil))
	// Requests from the core, unknown ids, garbage and frames for unknown
	// channels are ignored.
	_ = fake.SendJSON(map[string]any{"jsonrpc": "2.0", "id": 99, "method": "$/orphaned"})
	_ = fake.SendJSON(map[string]any{"jsonrpc": "2.0", "id": 12345, "result": 1})
	_ = fake.SendJSON(map[string]any{"jsonrpc": "2.0", "id": "x", "result": 1})
	_ = fake.Send(0, wire.Data, []byte("{"))
	_ = fake.Send(0, wire.Credit, wire.U32(1))
	_ = fake.Send(9, wire.Data, []byte("stray"))
	var s string
	if err := c.Call(t.Context(), "ping", nil, &s); err != nil || s != "pong" {
		t.Fatalf("%v %q", err, s)
	}
}

func TestCallerFromEnv(t *testing.T) {
	t.Parallel()
	env := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "same core", env: map[string]string{"HC_TERMINAL_SOCKET": "/s", "HC_TERMINAL_ID": "t3"}, want: "t3"},
		{name: "other core", env: map[string]string{"HC_TERMINAL_SOCKET": "/x", "HC_TERMINAL_ID": "t3"}},
		{name: "outside", env: map[string]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := core.CallerFromEnv(env(tt.env), "/s"); got != tt.want {
				t.Fatalf("got %q", got)
			}
		})
	}
	if core.CallerFromEnv(nil, "/s") != "" {
		t.Fatal("nil lookup")
	}
}

func TestRaceManyCallers(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{}, func(f *fakecore.Core, r fakecore.Request) bool {
		_ = f.Reply(r, r.Method)
		return true
	})
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			for j := range 20 {
				m := fmt.Sprintf("m%d.%d", i, j)
				var got string
				if err := c.Call(t.Context(), m, nil, &got); err != nil || got != m {
					t.Errorf("%s: %v %q", m, err, got)
				}
				_ = c.Supports("attach")
				_ = c.Hello()
				_ = strconv.Itoa(j)
			}
		})
	}
	wg.Wait()
}
