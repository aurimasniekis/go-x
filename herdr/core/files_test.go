package core_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
)

func TestFileMethods(t *testing.T) {
	t.Parallel()
	runGolden(t, []golden{
		{
			name: "put small", method: "terminal.put",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.Put(ctx, core.PutRequest{Terminal: "t7", Name: "a.png", Data: []byte("hi!")})
			},
			params: `{"terminal":"t7","name":"a.png","data":"aGkh"}`,
			result: `{"path":"/s/t7/a.png","bytes":3}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if r := as[*core.PutResult](t, got); r.Path != "/s/t7/a.png" || r.Bytes != 3 {
					t.Fatalf("%+v", r)
				}
			},
		},
		{
			name: "exec", method: "machine.exec",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.Exec(ctx, core.ExecRequest{
					Argv: []string{"cat"}, On: "box", Cwd: "/w", Env: map[string]string{"A": "1"},
					Input: []byte("in"), Timeout: 90 * time.Second,
				})
			},
			params: `{"argv":["cat"],"on":"box","cwd":"/w","env":{"A":"1"},"input":"aW4=","timeout":90}`,
			result: `{"code":0,"stdout":"aW4=","stderr":"","truncated":false,"timed_out":false,"ms":1500}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				r := as[*core.ExecResult](t, got)
				if *r.Code != 0 || string(r.Stdout) != "in" || len(r.Stderr) != 0 || r.Elapsed != 1500*time.Millisecond {
					t.Fatalf("%+v", r)
				}
			},
		},
		{
			name: "exec line, empty stdin, signal", method: "machine.exec",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.Exec(ctx, core.ExecRequest{Line: "kill -9 $$", Input: []byte{}})
			},
			params: `{"line":"kill -9 $$","input":""}`,
			result: `{"code":null,"signal":9,"stdout":"","stderr":"ZXJy","truncated":true,"timed_out":true,"ms":0}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				r := as[*core.ExecResult](t, got)
				if r.Code != nil || *r.Signal != 9 || string(r.Stderr) != "err" || !r.Truncated || !r.TimedOut {
					t.Fatalf("%+v", r)
				}
			},
		},
		{
			name: "read file", method: "file.read",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.ReadFile(ctx, core.FileRequest{Path: "a.txt", Cwd: "/w", On: "box"}, 2, 10)
			},
			params: `{"path":"a.txt","cwd":"/w","on":"box","offset":2,"limit":10}`,
			result: `{"text":"b\n","first":2,"last":2,"lines":2}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if r := as[*core.FileReadResult](t, got); r.Text != "b\n" || r.Lines != 2 {
					t.Fatalf("%+v", r)
				}
			},
		},
		{
			name: "write file", method: "file.write",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.WriteFile(ctx, core.FileRequest{Path: "/w/a.txt"}, []byte("x"))
			},
			params: `{"path":"/w/a.txt","data":"eA=="}`,
			result: `{"path":"/w/a.txt","bytes":1}`,
		},
		{
			name: "edit file", method: "file.edit",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.EditFile(ctx, core.FileRequest{Path: "/w/a.txt"}, core.Edit{Old: "a", New: "b"})
			},
			params: `{"path":"/w/a.txt","edits":[{"old":"a","new":"b"}]}`,
			result: `{"path":"/w/a.txt","bytes":1}`,
		},
		{
			name: "edit file without edits", method: "file.edit",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.EditFile(ctx, core.FileRequest{Path: "/w/a.txt"})
			},
			params: `{"path":"/w/a.txt","edits":[]}`,
			result: `{"path":"/w/a.txt","bytes":1}`,
		},
		{
			name: "get doc", method: "doc.get",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.GetDoc(ctx, "app", "box") },
			params: `{"name":"app","on":"box"}`,
			result: `{"value":{"a":1},"version":3}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if d := as[*core.Doc](t, got); string(d.Value) != `{"a":1}` || d.Version != 3 {
					t.Fatalf("%+v", d)
				}
			},
		},
		{
			name: "get doc never written", method: "doc.get",
			call:   func(ctx context.Context, c *core.Client) (any, error) { return c.GetDoc(ctx, "app", "") },
			params: `{"name":"app"}`,
			result: `{"value":null,"version":0}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if d := as[*core.Doc](t, got); string(d.Value) != `null` || d.Version != 0 {
					t.Fatalf("%+v", d)
				}
			},
		},
		{
			name: "set doc", method: "doc.set",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.SetDoc(ctx, core.SetDocRequest{Name: "app", Value: json.RawMessage(`[1,2]`), Version: 3, On: "box"})
			},
			params: `{"name":"app","value":[1,2],"version":3,"on":"box"}`,
			result: `{"version":4}`,
			check: func(t *testing.T, got any) {
				t.Helper()
				if v := as[uint64](t, got); v != 4 {
					t.Fatalf("version %d", v)
				}
			},
		},
		{
			name: "delete doc", method: "doc.set",
			call: func(ctx context.Context, c *core.Client) (any, error) {
				return c.SetDoc(ctx, core.SetDocRequest{Name: "app", Version: 4})
			},
			params: `{"name":"app","value":null,"version":4}`,
			result: `{"version":5}`,
		},
	})
}

func TestFileLimits(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{}, nil)
	big := make([]byte, 8<<20+1)
	if _, err := c.Put(t.Context(), core.PutRequest{Terminal: "t1", Data: big}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("put: %v", err)
	}
	if _, err := c.Exec(t.Context(), core.ExecRequest{Line: "cat", Input: big}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("exec: %v", err)
	}
	if _, err := c.WriteFile(t.Context(), core.FileRequest{Path: "/a"}, big); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("write: %v", err)
	}
	if _, err := c.SetDoc(t.Context(), core.SetDocRequest{Name: "a", Value: json.RawMessage(`{`)}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("set doc not JSON: %v", err)
	}
	huge := json.RawMessage(`"` + string(bytes.Repeat([]byte("x"), 1<<20)) + `"`)
	if _, err := c.SetDoc(t.Context(), core.SetDocRequest{Name: "a", Value: huge}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("set doc too big: %v", err)
	}
}

func TestFileErrors(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{}, func(f *fakecore.Core, r fakecore.Request) bool {
		if r.Method == "machine.exec" {
			_ = f.Reply(r, map[string]any{"stdout": "!!", "stderr": ""})
			return true
		}
		_ = f.ReplyError(r, fakecore.RPCError{Kind: "io", Message: "disk"})
		return true
	})
	if _, err := c.Exec(t.Context(), core.ExecRequest{Line: "x"}); !errors.Is(err, core.ErrProtocol) {
		t.Errorf("exec stdout: %v", err)
	}
	calls := []func() error{
		func() error { _, err := c.Put(t.Context(), core.PutRequest{Terminal: "t1"}); return err },
		func() error { _, err := c.ReadFile(t.Context(), core.FileRequest{Path: "/a"}, 0, 0); return err },
		func() error { _, err := c.WriteFile(t.Context(), core.FileRequest{Path: "/a"}, nil); return err },
		func() error { _, err := c.EditFile(t.Context(), core.FileRequest{Path: "/a"}); return err },
		func() error { _, err := c.GetDoc(t.Context(), "a", ""); return err },
		func() error { _, err := c.SetDoc(t.Context(), core.SetDocRequest{Name: "a"}); return err },
	}
	for i, call := range calls {
		if err := call(); core.KindOf(err) != core.KindIO {
			t.Errorf("call %d: %v", i, err)
		}
	}
	c2, _ := newClient(t, fakecore.Hello{}, func(f *fakecore.Core, r fakecore.Request) bool {
		_ = f.Reply(r, map[string]any{"stdout": "", "stderr": "!!"})
		return true
	})
	if _, err := c2.Exec(t.Context(), core.ExecRequest{Line: "x"}); !errors.Is(err, core.ErrProtocol) {
		t.Errorf("exec stderr: %v", err)
	}
}

var hexTransfer = regexp.MustCompile(`^[0-9a-f]{32}$`)

// chunkedCore answers the put_* methods and records every request.
type chunkedCore struct {
	failOn string
	got    []fakecore.Request
	data   []byte
	// aborted is closed once put_abort arrived.
	aborted chan struct{}
}

func (cc *chunkedCore) handle(f *fakecore.Core, r fakecore.Request) bool {
	cc.got = append(cc.got, r)
	if r.Method == cc.failOn {
		_ = f.ReplyError(r, fakecore.RPCError{Kind: "finished", Message: "gone"})
		return true
	}
	var p struct {
		Transfer string `json:"transfer"`
		Offset   int    `json:"offset"`
		Data     string `json:"data"`
	}
	_ = json.Unmarshal(r.Params, &p)
	switch r.Method {
	case "terminal.put_begin":
		_ = f.Reply(r, map[string]any{"transfer": p.Transfer})
	case "terminal.put_chunk":
		b, _ := base64.StdEncoding.DecodeString(p.Data)
		cc.data = append(cc.data, b...)
		_ = f.Reply(r, map[string]any{"bytes": len(cc.data)})
	case "terminal.put_finish":
		_ = f.Reply(r, map[string]any{"path": "/s/big.bin", "bytes": len(cc.data)})
	case "terminal.put_abort":
		_ = f.Reply(r, map[string]any{})
		close(cc.aborted)
	default:
		return false
	}
	return true
}

func TestPutChunked(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("0123456789abcdef"), (2<<20+100)/16)
	tests := []struct {
		name    string
		failOn  string
		methods []string
		wantErr bool
	}{
		{name: "ok", methods: []string{"terminal.put_begin", "terminal.put_chunk", "terminal.put_chunk", "terminal.put_chunk", "terminal.put_finish"}},
		{name: "begin fails", failOn: "terminal.put_begin", wantErr: true, methods: []string{"terminal.put_begin", "terminal.put_abort"}},
		{name: "chunk fails", failOn: "terminal.put_chunk", wantErr: true, methods: []string{"terminal.put_begin", "terminal.put_chunk", "terminal.put_abort"}},
		{name: "finish fails", failOn: "terminal.put_finish", wantErr: true, methods: []string{"terminal.put_begin", "terminal.put_chunk", "terminal.put_chunk", "terminal.put_chunk", "terminal.put_finish", "terminal.put_abort"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cc := &chunkedCore{failOn: tt.failOn, aborted: make(chan struct{})}
			c, fake := newClient(t, fakecore.Hello{}, cc.handle)
			r, err := c.Put(t.Context(), core.PutRequest{Terminal: "t7", Name: "big.bin", Data: data})
			if tt.wantErr {
				if core.KindOf(err) != core.KindFinished {
					t.Fatalf("err = %v", err)
				}
				// The abort is queued, not awaited: wait for it to reach the fake.
				<-cc.aborted
				_ = c.Close()
				<-fake.Done()
			} else if err != nil || r.Bytes != len(data) || !bytes.Equal(cc.data, data) {
				t.Fatalf("%+v %v", r, err)
			}
			var methods []string
			var transfer string
			for i, req := range cc.got {
				methods = append(methods, req.Method)
				var p struct {
					Transfer string `json:"transfer"`
					Offset   int    `json:"offset"`
					Bytes    int    `json:"bytes"`
					Terminal string `json:"terminal"`
				}
				_ = json.Unmarshal(req.Params, &p)
				if i == 0 {
					transfer = p.Transfer
					if !hexTransfer.MatchString(transfer) || p.Bytes != len(data) || p.Terminal != "t7" {
						t.Fatalf("begin %s", req.Params)
					}
				} else if p.Transfer != transfer {
					t.Fatalf("%s: transfer %q, want %q", req.Method, p.Transfer, transfer)
				}
				if req.Method == "terminal.put_chunk" && p.Offset != (i-1)<<20 {
					t.Fatalf("chunk %d at offset %d", i, p.Offset)
				}
			}
			if len(methods) != len(tt.methods) {
				t.Fatalf("methods %v, want %v", methods, tt.methods)
			}
			for i := range methods {
				if methods[i] != tt.methods[i] {
					t.Fatalf("methods %v, want %v", methods, tt.methods)
				}
			}
		})
	}
}

func TestPutSingleWhenChunksUnavailable(t *testing.T) {
	t.Parallel()
	data := make([]byte, 2<<20)
	tests := []struct {
		name     string
		terminal string
		features []string
	}{
		{name: "remote terminal", terminal: "box/t7"},
		{name: "no put_chunks feature", terminal: "t7", features: []string{"attach"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var params json.RawMessage
			c, _ := newClient(t, fakecore.Hello{Features: tt.features}, replyWith("terminal.put", map[string]any{"path": "/p", "bytes": len(data)}, &params))
			if _, err := c.Put(t.Context(), core.PutRequest{Terminal: tt.terminal, Name: "x", Data: data}); err != nil {
				t.Fatal(err)
			}
			if len(params) < len(data) {
				t.Fatalf("params %d bytes", len(params))
			}
		})
	}
}
