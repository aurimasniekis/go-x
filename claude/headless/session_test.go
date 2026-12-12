package headless_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

// start starts a session on a fake playing s.
func start(t *testing.T, s headlesstest.Script, opts ...headless.Option) (*headlesstest.Fake, *headless.Session) {
	t.Helper()
	f, c := fake(t, s)
	sess, err := c.Start(t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return f, sess
}

func TestSessionAsk(t *testing.T) {
	t.Parallel()
	f, s := start(t, headlesstest.Script{headlesstest.Serve()})
	if s.Init() != nil || s.SessionID() != "" {
		t.Fatal("init before the first turn")
	}
	if ir := s.Initialize(); ir == nil || ir.OutputStyle != "default" || len(ir.Raw) == 0 {
		t.Fatalf("Initialize() = %+v", ir)
	}
	for _, q := range []string{"one", "two"} {
		res, err := s.Ask(t.Context(), q)
		if err != nil || res.Result != "echo: "+q {
			t.Fatalf("Ask(%q) = %v, %v", q, res, err)
		}
	}
	if s.SessionID() != headlesstest.SessionID {
		t.Fatalf("SessionID() = %q", s.SessionID())
	}
	id, err := s.Send(t.Context(), headless.Prompt{
		Content:  []headless.ContentBlock{headless.TextBlock{Text: "blocks"}},
		UUID:     "00000000-0000-4000-8000-0000000000ff",
		Priority: headless.PriorityNext,
	})
	if err != nil || id != "00000000-0000-4000-8000-0000000000ff" {
		t.Fatalf("Send = %q, %v", id, err)
	}
	var texts []string
	for m, err := range s.Turn(t.Context()) {
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := m.(*headless.AssistantMessage); ok {
			texts = append(texts, a.Text())
		}
	}
	if strings.Join(texts, ",") != "echo: blocks" {
		t.Fatalf("texts = %q", texts)
	}
	if err := s.CloseInput(); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseInput(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SendText(t.Context(), "late"); !errors.Is(err, headless.ErrClosed) {
		t.Fatalf("Send after CloseInput = %v", err)
	}
	if err := s.Wait(); err != nil {
		t.Fatal(err)
	}
	for _, err := range s.Messages() {
		t.Fatalf("Messages after the end yielded %v", err)
	}
	if _, err := s.Control(t.Context(), "mcp_status", nil); !errors.Is(err, headless.ErrClosed) {
		t.Fatalf("Control after the end = %v", err)
	}
	if !stdinHas(calls(t, f)[0], `"priority":"next"`, `"type":"text"`) {
		t.Fatalf("stdin = %q", calls(t, f)[0].Stdin)
	}
}

func TestSessionControl(t *testing.T) {
	t.Parallel()
	f, s := start(t, headlesstest.Script{headlesstest.Serve()})
	ctx := t.Context()
	steps := []struct {
		name string
		call func() error
		want string
	}{
		{"interrupt", func() error { _, err := s.Interrupt(ctx, false); return err }, `"subtype":"interrupt"}`},
		{"interrupt queued", func() error { _, err := s.Interrupt(ctx, true); return err }, `"cancel_queued":true`},
		{"mode", func() error { return s.SetPermissionMode(ctx, headless.PermissionPlan) }, `"mode":"plan"`},
		{"model", func() error { return s.SetModel(ctx, "haiku") }, `"model":"haiku"`},
		{"default model", func() error { return s.SetModel(ctx, "") }, `"model":null`},
		{"context", func() error { _, err := s.ContextUsage(ctx); return err }, `get_context_usage`},
		{"rewind", func() error { return s.RewindFiles(ctx, "u1") }, `"user_message_id":"u1"`},
		{"reconnect", func() error { return s.ReconnectMCPServer(ctx, "docs") }, `"subtype":"mcp_reconnect","serverName":"docs"`},
		{"toggle", func() error { return s.ToggleMCPServer(ctx, "docs", false) }, `"enabled":false`},
		{"stop task", func() error { return s.StopTask(ctx, "task_1") }, `"task_id":"task_1"`},
		{"thinking", func() error { return s.SetMaxThinkingTokens(ctx, 1000) }, `"max_thinking_tokens":1000`},
		{"thinking default", func() error { return s.SetMaxThinkingTokens(ctx, 0) }, `"max_thinking_tokens":null`},
		{"flag settings", func() error { return s.ApplyFlagSettings(ctx, map[string]any{"model": nil}) }, `"settings":{"model":null}`},
		{"mcp servers", func() error { _, err := s.SetMCPServers(ctx, nil); return err }, `"servers":{}`},
		{"reload", func() error { _, err := s.ReloadPlugins(ctx); return err }, `reload_plugins`},
		{"raw", func() error { _, err := s.Control(ctx, "custom_thing", struct{ X int }{7}); return err }, `"subtype":"custom_thing","X":7`},
	}
	for _, st := range steps {
		if err := st.call(); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
	}
	status, err := s.MCPStatus(ctx)
	if err != nil || len(status) != 1 || status[0].Name != "docs" || status[0].Status != "connected" || len(status[0].Raw) == 0 {
		t.Fatalf("MCPStatus = %+v, %v", status, err)
	}
	if _, err := s.Control(ctx, "bad", []int{1}); !errors.Is(err, headless.ErrInvalidOption) {
		t.Fatalf("Control with an array payload = %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	call := calls(t, f)[0]
	for _, st := range steps {
		if !stdinHas(call, st.want) {
			t.Errorf("%s: no input line contains %s", st.name, st.want)
		}
	}
}

func TestSessionControlError(t *testing.T) {
	t.Parallel()
	_, s := start(t, headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("control_request:set_model"),
		headlesstest.RespondError("unknown model"),
		headlesstest.Expect("control_request:mcp_status"),
		headlesstest.Respond(`{"mcpServers":"nope"}`),
		headlesstest.WaitEOF(),
	})
	err := s.SetModel(t.Context(), "nope")
	ce, ok := errors.AsType[*headless.ControlError](err)
	if !ok || ce.Subtype != "set_model" || ce.Message != "unknown model" {
		t.Fatalf("SetModel = %v, want *ControlError", err)
	}
	if _, err := s.MCPStatus(t.Context()); err == nil {
		t.Fatal("MCPStatus accepted a malformed response")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.StopTask(ctx, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("StopTask with a canceled ctx = %v", err)
	}
	if _, err := s.SendText(ctx, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("SendText with a canceled ctx = %v", err)
	}
}

func TestSessionErrors(t *testing.T) {
	t.Parallel()
	t.Run("slow consumer", func(t *testing.T) {
		t.Parallel()
		_, s := start(t, headlesstest.Script{headlesstest.Serve()}, headless.WithMessageBuffer(2))
		if _, err := s.SendText(t.Context(), "flood"); err != nil {
			t.Fatal(err)
		}
		if err := s.Wait(); !errors.Is(err, headless.ErrSlowConsumer) {
			t.Fatalf("Wait = %v, want ErrSlowConsumer", err)
		}
		var last error
		for _, err := range s.Messages() {
			last = err
		}
		if !errors.Is(last, headless.ErrSlowConsumer) {
			t.Fatalf("Messages ended with %v", last)
		}
	})
	t.Run("ended mid turn", func(t *testing.T) {
		t.Parallel()
		_, s := start(t, headlesstest.Script{headlesstest.Handshake(), headlesstest.Expect("user"), headlesstest.Exit(0)})
		if _, err := s.Ask(t.Context(), "hi"); !errors.Is(err, headless.ErrNoResult) {
			t.Fatalf("Ask = %v, want ErrNoResult", err)
		}
	})
	t.Run("error result", func(t *testing.T) {
		t.Parallel()
		_, s := start(t, headlesstest.Script{
			headlesstest.Handshake(), headlesstest.Expect("user"),
			headlesstest.Emit(headlesstest.ErrorResult(headless.ResultErrorDuringExecution, "boom")),
			headlesstest.WaitEOF(), headlesstest.Exit(1),
		})
		res, err := s.Ask(t.Context(), "hi")
		if _, ok := errors.AsType[*headless.ResultError](err); !ok || res == nil {
			t.Fatalf("Ask = %v, %v", res, err)
		}
		if err := s.Close(); !errors.As(err, new(*headless.ResultError)) {
			t.Fatalf("Close = %v, want the *ResultError", err)
		}
	})
	t.Run("turn ctx", func(t *testing.T) {
		t.Parallel()
		_, s := start(t, headlesstest.Script{headlesstest.Handshake(), headlesstest.WaitEOF()})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for _, err := range s.Turn(ctx) {
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Turn = %v", err)
			}
		}
		if _, err := s.Ask(ctx, "x"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Ask = %v", err)
		}
	})
	t.Run("start fails", func(t *testing.T) {
		t.Parallel()
		_, c := fake(t, headlesstest.Script{headlesstest.Expect("control_request:initialize"), headlesstest.RespondError("nope"), headlesstest.WaitEOF()})
		_, err := c.Start(t.Context())
		if _, ok := errors.AsType[*headless.ControlError](err); !ok {
			t.Fatalf("Start = %v, want *ControlError", err)
		}
	})
	t.Run("start ctx", func(t *testing.T) {
		t.Parallel()
		_, c := fake(t, headlesstest.Script{headlesstest.Hang()})
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			cancel()
		}()
		if _, err := c.Start(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Start = %v, want context.Canceled", err)
		}
	})
}

// TestSessionRace sends prompts and control requests from many goroutines
// while another reads messages; run it with -race.
func TestSessionRace(t *testing.T) {
	t.Parallel()
	_, s := start(t, headlesstest.Script{headlesstest.Serve()})
	const workers, each = 4, 5
	results := make(chan int)
	go func() {
		n := 0
		for m, err := range s.Messages() {
			if err != nil {
				t.Error(err)
			}
			if _, ok := m.(*headless.Result); ok {
				n++
			}
			_ = s.Init()
			_ = s.SessionID()
		}
		results <- n
	}()
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range each {
				if _, err := s.SendText(t.Context(), fmt.Sprintf("w%d-%d", w, i)); err != nil {
					t.Error(err)
				}
				if err := s.SetModel(t.Context(), "haiku"); err != nil {
					t.Error(err)
				}
				if _, err := s.Interrupt(t.Context(), false); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if err := s.CloseInput(); err != nil {
		t.Fatal(err)
	}
	if n := <-results; n != workers*each {
		t.Fatalf("got %d results, want %d", n, workers*each)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPromptContent(t *testing.T) {
	t.Parallel()
	f, s := start(t, headlesstest.Script{headlesstest.Handshake(), headlesstest.WaitEOF()})
	_, err := s.Send(t.Context(), headless.Prompt{Content: []headless.ContentBlock{
		headless.TextBlock{Text: "see"},
		headless.ImageBlock{Source: headless.Base64Source("image/png", []byte("png"))},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !stdinHas(calls(t, f)[0], `"content":[{"type":"text","text":"see"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"cG5n"}}]`) {
		t.Fatalf("stdin = %q", calls(t, f)[0].Stdin)
	}
}
