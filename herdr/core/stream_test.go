package core_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

const streamChannel = 5

// attach opens a stream against the fake and returns the attach params
// the client sent.
func attach(t *testing.T, c *core.Client, fake *fakecore.Core, req core.AttachRequest, result map[string]any) (*core.Stream, json.RawMessage) {
	t.Helper()
	type res struct {
		s   *core.Stream
		err error
	}
	done := make(chan res, 1)
	go func() {
		s, err := c.Attach(t.Context(), req)
		done <- res{s, err}
	}()
	r := next(t, fake)
	if r.Method != "terminal.attach" {
		t.Fatalf("method %s", r.Method)
	}
	if result == nil {
		result = map[string]any{}
	}
	result["channel"] = streamChannel
	if _, ok := result["terminal"]; !ok {
		result["terminal"] = json.RawMessage(terminalJSON)
	}
	if err := fake.Reply(r, result); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("Attach: %v", got.err)
	}
	return got.s, r.Params
}

func frame(t *testing.T, fake *fakecore.Core) wire.Frame {
	t.Helper()
	f, ok := <-fake.Frames()
	if !ok {
		t.Fatal("fake core stopped")
	}
	return f
}

func send(t *testing.T, fake *fakecore.Core, kind byte, payload []byte) {
	t.Helper()
	if err := fake.Send(streamChannel, kind, payload); err != nil {
		t.Fatal(err)
	}
}

func TestAttachParams(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		features []string
		req      core.AttachRequest
		want     string
	}{
		{
			name: "all",
			req: core.AttachRequest{
				Terminal: "t7", Cols: 80, Rows: 24, History: 100, Observe: true, Resumed: true,
				Display: &core.Display{BG: "#000000"}, SizeControl: true, ResizeNotifications: true,
			},
			want: `{"terminal":"t7","cols":80,"rows":24,"history":100,"observe":true,"resumed":true,
				"display":{"bg":"#000000"},"size_control":true,"resize_notifications":true,"caller":"t9"}`,
		},
		{
			name:     "features not offered",
			features: []string{"attach"},
			req:      core.AttachRequest{Terminal: "t7", Cols: 1, Rows: 65535, SizeControl: true, ResizeNotifications: true},
			want:     `{"terminal":"t7","cols":1,"rows":65535,"caller":"t9"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, fake := newClient(t, fakecore.Hello{Features: tt.features}, nil, core.WithCaller("t9"))
			s, params := attach(t, c, fake, tt.req, map[string]any{"size_control": true, "automatic_input": true})
			mustJSON(t, params, tt.want)
			if s.Terminal().Address != "t7" {
				t.Fatalf("terminal %+v", s.Terminal())
			}
			wantAuto := tt.features == nil
			if got := s.Negotiated(); !got.SizeControl || got.AutomaticInput != wantAuto || got.ResizeNotifications {
				t.Fatalf("negotiated %+v", got)
			}
		})
	}
}

func TestAttachInvalid(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{}, nil)
	for _, size := range [][2]int{{0, 24}, {80, 0}, {65536, 1}, {-1, -1}} {
		_, err := c.Attach(t.Context(), core.AttachRequest{Terminal: "t1", Cols: size[0], Rows: size[1]})
		if !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%v: %v", size, err)
		}
	}
	c2, _ := newClient(t, fakecore.Hello{Methods: []string{"hello"}}, nil)
	if _, err := c2.Attach(t.Context(), core.AttachRequest{Terminal: "t1", Cols: 1, Rows: 1}); !errors.Is(err, core.ErrUnsupported) {
		t.Errorf("unsupported: %v", err)
	}
}

func TestAttachErrors(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{}, func(f *fakecore.Core, r fakecore.Request) bool {
		if bytes.Contains(r.Params, []byte(`"bad"`)) {
			_ = f.Reply(r, map[string]any{"channel": "x"})
		} else {
			_ = f.ReplyError(r, fakecore.RPCError{Kind: "finished", Message: "finished"})
		}
		return true
	})
	if _, err := c.Attach(t.Context(), core.AttachRequest{Terminal: "t1", Cols: 1, Rows: 1}); core.KindOf(err) != core.KindFinished {
		t.Errorf("finished: %v", err)
	}
	if _, err := c.Attach(t.Context(), core.AttachRequest{Terminal: "bad", Cols: 1, Rows: 1}); !errors.Is(err, core.ErrProtocol) {
		t.Errorf("bad reply: %v", err)
	}
}

func TestStreamReadsInOrderAndReturnsCredit(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, map[string]any{"size_control": true})
	send(t, fake, wire.Data, []byte("paint"))
	send(t, fake, wire.Resize, wire.Size(100, 30))
	send(t, fake, wire.SizeControl, append(wire.Size(120, 40), 1))
	send(t, fake, wire.SizeControl, append(wire.Size(90, 20), 0))
	send(t, fake, wire.Resize, []byte{1}) // malformed: skipped
	send(t, fake, wire.Data, []byte("live"))
	want := []core.Chunk{
		{Kind: core.ChunkOutput, Data: []byte("paint")},
		{Kind: core.ChunkResize, Size: core.Size{Cols: 100, Rows: 30}},
		{Kind: core.ChunkSizeControl, Size: core.Size{Cols: 120, Rows: 40}, Leader: true},
		{Kind: core.ChunkSizeControl, Size: core.Size{Cols: 90, Rows: 20}},
		{Kind: core.ChunkOutput, Data: []byte("live")},
	}
	for i, w := range want {
		got, err := s.Next(t.Context())
		if err != nil {
			t.Fatalf("chunk %d: %v", i, err)
		}
		if got.Kind != w.Kind || !bytes.Equal(got.Data, w.Data) || got.Size != w.Size || got.Leader != w.Leader {
			t.Fatalf("chunk %d = %+v, want %+v", i, got, w)
		}
	}
	for _, n := range []uint32{5, 4} {
		f := frame(t, fake)
		if f.Channel != streamChannel || f.Kind != wire.Credit || !bytes.Equal(f.Payload, wire.U32(n)) {
			t.Fatalf("credit frame %+v, want %d", f, n)
		}
	}
	if _, ok := s.End(); ok {
		t.Fatal("ended")
	}
}

func TestStreamEndAndRead(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, nil)
	send(t, fake, wire.Data, []byte("hello "))
	send(t, fake, wire.Resize, wire.Size(10, 10))
	send(t, fake, wire.Data, []byte("world"))
	send(t, fake, wire.Close, []byte(`{"reason":"exited","exit_code":3}`))
	got, err := io.ReadAll(s)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello world" {
		t.Fatalf("read %q", got)
	}
	end, ok := s.End()
	if !ok || end.Reason != core.ReasonExited || *end.ExitCode != 3 || end.Signal != nil {
		t.Fatalf("end %+v %v", end, ok)
	}
	if _, err := s.Next(t.Context()); !errors.Is(err, io.EOF) {
		t.Fatalf("next after end: %v", err)
	}
	if _, err := s.Write([]byte("x")); !errors.Is(err, core.ErrStreamEnded) || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write after end: %v", err)
	}
	for name, err := range map[string]error{
		"resize": s.Resize(10, 10),
		"focus":  s.Focus(true),
		"facts":  s.SetFacts(core.Display{}, nil),
	} {
		if !errors.Is(err, core.ErrStreamEnded) {
			t.Errorf("%s after end: %v", name, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close after end: %v", err)
	}
	// The client sends nothing for a stream the core ended.
	select {
	case f := <-fake.Frames():
		if f.Kind != wire.Credit {
			t.Fatalf("unexpected frame %+v", f)
		}
	default:
	}
}

func TestStreamEndWithoutReason(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, nil)
	send(t, fake, wire.Close, nil)
	if _, err := s.Next(t.Context()); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if _, ok := s.End(); ok {
		t.Fatal("empty CLOSE has no reason")
	}
}

func TestStreamWrites(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, map[string]any{"automatic_input": true})
	steps := []struct {
		name    string
		do      func() error
		kind    byte
		payload string
	}{
		{"write", func() error { _, err := s.Write([]byte("ls\r")); return err }, wire.Data, "ls\r"},
		{"automatic", func() error { _, err := s.WriteAutomatic([]byte("\x1b[1;1R")); return err }, wire.AutomaticInput, "\x1b[1;1R"},
		{"resize", func() error { return s.Resize(132, 43) }, wire.Resize, string(wire.Size(132, 43))},
		{"focus on", func() error { return s.Focus(true) }, wire.Focus, "\x01"},
		{"focus off", func() error { return s.Focus(false) }, wire.Focus, "\x00"},
		{"facts", func() error {
			return s.SetFacts(core.Display{FG: "#ffffff", Cell: []int{9, 18}}, &core.Size{Cols: 100, Rows: 50})
		}, wire.Facts, `{"fg":"#ffffff","cell":[9,18],"size":{"cols":100,"rows":50}}`},
		{"facts without size", func() error { return s.SetFacts(core.Display{}, nil) }, wire.Facts, `{}`},
	}
	for _, st := range steps {
		if err := st.do(); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		f := frame(t, fake)
		if f.Channel != streamChannel || f.Kind != st.kind || string(f.Payload) != st.payload {
			t.Fatalf("%s: frame %+v", st.name, f)
		}
	}
	if err := s.Resize(0, 1); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("resize 0: %v", err)
	}
	if _, err := s.Write(nil); err != nil {
		t.Fatalf("empty write: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if f := frame(t, fake); f.Kind != wire.Close || len(f.Payload) != 0 {
		t.Fatalf("close frame %+v", f)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if _, err := s.Next(t.Context()); !errors.Is(err, core.ErrClosed) {
		t.Fatalf("next after close: %v", err)
	}
	if err := s.Focus(true); !errors.Is(err, core.ErrClosed) {
		t.Fatalf("focus after close: %v", err)
	}
	// The core's acknowledging CLOSE and late output are dropped.
	send(t, fake, wire.Data, []byte("late"))
	send(t, fake, wire.Close, nil)
}

func TestStreamWriteSplitsLargeInput(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, nil)
	big := bytes.Repeat([]byte("x"), wire.MaxPayload+10)
	n, err := s.Write(big)
	if err != nil || n != len(big) {
		t.Fatalf("write %d %v", n, err)
	}
	if f := frame(t, fake); len(f.Payload) != wire.MaxPayload {
		t.Fatalf("first frame %d bytes", len(f.Payload))
	}
	if f := frame(t, fake); len(f.Payload) != 10 {
		t.Fatalf("second frame %d bytes", len(f.Payload))
	}
}

func TestStreamAutomaticInputUnsupported(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{Features: []string{"attach"}}, nil)
	s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, map[string]any{"automatic_input": true})
	if _, err := s.WriteAutomatic([]byte("x")); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal(err)
	}
}

func TestStreamConnectionLost(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, nil)
	send(t, fake, wire.Data, []byte("a"))
	_ = fake.Close()
	if c, err := s.Next(t.Context()); err != nil || string(c.Data) != "a" {
		t.Fatalf("queued output: %+v %v", c, err)
	}
	if _, err := s.Next(t.Context()); !errors.Is(err, core.ErrConnectionLost) {
		t.Fatalf("next: %v", err)
	}
	if _, err := s.Write([]byte("x")); !errors.Is(err, core.ErrConnectionLost) {
		t.Fatalf("write: %v", err)
	}
	if _, ok := s.End(); ok {
		t.Fatal("connection loss is not a core end")
	}
}

// TestStreamOverrun checks that a core sending past its credit never blocks
// the reader: the fake writes over an unbuffered pipe, so the loop below
// only finishes if the reader keeps consuming. The overflow ends the stream
// with ErrProtocol, reported by Next, and the queued output is dropped.
func TestStreamOverrun(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, nil)
	chunk := bytes.Repeat([]byte("y"), 1<<20)
	for range 9 {
		send(t, fake, wire.Data, chunk)
	}
	if f := frame(t, fake); f.Kind != wire.Close {
		t.Fatalf("frame %+v", f)
	}
	if _, err := s.Next(t.Context()); !errors.Is(err, core.ErrProtocol) {
		t.Fatalf("next: %v", err)
	}
}

func TestStreamNextContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, fake := fakecore.Pipe(fakecore.Hello{}, nil)
		c, err := core.NewClient(t.Context(), conn)
		if err != nil {
			t.Fatal(err)
		}
		s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, nil)
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			synctest.Wait()
			cancel()
		}()
		if _, err := s.Next(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("next: %v", err)
		}
		_ = c.Close()
		<-fake.Done()
	})
}

func TestAttachCanceledClosesLateStream(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn, fake := fakecore.Pipe(fakecore.Hello{}, nil)
		c, err := core.NewClient(t.Context(), conn)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := c.Attach(ctx, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24})
			done <- err
		}()
		r := next(t, fake)
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("attach: %v", err)
		}
		if cr := next(t, fake); cr.Method != "$/cancelRequest" {
			t.Fatalf("got %s", cr.Method)
		}
		// The core answers anyway: the client closes the stream it opened.
		if err := fake.Reply(r, map[string]any{"channel": streamChannel, "terminal": json.RawMessage(terminalJSON)}); err != nil {
			t.Fatal(err)
		}
		if f := frame(t, fake); f.Channel != streamChannel || f.Kind != wire.Close {
			t.Fatalf("frame %+v", f)
		}
		_ = c.Close()
		<-fake.Done()
	})
}

func TestStreamMarksRepaints(t *testing.T) {
	t.Parallel()
	type in struct {
		kind    byte
		payload string
	}
	resize := string(wire.Size(100, 30))
	tests := []struct {
		name   string
		frames []in
		want   []bool // Repaint of each ChunkOutput, in order
	}{
		{
			name:   "first paint only",
			frames: []in{{wire.Data, "paint"}, {wire.Data, "live"}, {wire.Data, "more"}},
			want:   []bool{true, false, false},
		},
		{
			name: "replacement paint after a resize notice",
			frames: []in{
				{wire.Data, "paint"},
				{wire.Data, "live"},
				{wire.Resize, resize},
				{wire.Data, "repaint"},
				{wire.Data, "rest of it"},
				{wire.Data, "live"},
			},
			want: []bool{true, false, true, false, false},
		},
		{
			name:   "resize notice before the first paint",
			frames: []in{{wire.Resize, resize}, {wire.Data, "paint"}, {wire.Data, "live"}},
			want:   []bool{true, false},
		},
		{
			name: "size control does not mark a repaint",
			frames: []in{
				{wire.SizeControl, string(append(wire.Size(90, 20), 1))},
				{wire.Data, "paint"},
				{wire.SizeControl, string(append(wire.Size(80, 24), 0))},
				{wire.Data, "live"},
			},
			want: []bool{true, false},
		},
		{
			name:   "malformed resize is skipped",
			frames: []in{{wire.Data, "paint"}, {wire.Resize, "x"}, {wire.Data, "live"}},
			want:   []bool{true, false},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, fake := newClient(t, fakecore.Hello{}, nil)
			s, _ := attach(t, c, fake, core.AttachRequest{Terminal: "t7", Cols: 80, Rows: 24}, nil)
			for _, f := range tt.frames {
				send(t, fake, f.kind, []byte(f.payload))
			}
			send(t, fake, wire.Close, []byte(`{"reason":"exited"}`))
			var got []bool
			for {
				ch, err := s.Next(t.Context())
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if ch.Kind == core.ChunkOutput {
					got = append(got, ch.Repaint)
				} else if ch.Repaint {
					t.Fatalf("Repaint set on %+v", ch)
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("Repaint = %v, want %v", got, tt.want)
			}
		})
	}
}
