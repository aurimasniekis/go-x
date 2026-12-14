package logger_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/logger"
	"github.com/aurimasniekis/go-x/redact"
)

func build(t *testing.T, cfg logger.Config, opts ...logger.Option) (*slog.Logger, *bytes.Buffer, *slog.LevelVar) {
	t.Helper()
	var buf bytes.Buffer
	opts = append([]logger.Option{logger.WithReplaceAttr(dropTime)}, opts...)
	l, lv, err := logger.New(&buf, cfg, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return l, &buf, lv
}

func TestParseLevel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in      string
		want    slog.Level
		wantErr bool
	}{
		{"", slog.LevelInfo, false},
		{"debug", slog.LevelDebug, false},
		{" INFO ", slog.LevelInfo, false},
		{"warn", slog.LevelWarn, false},
		{"Warning", slog.LevelWarn, false},
		{"error", slog.LevelError, false},
		{"debug-2", slog.LevelDebug - 2, false},
		{"warning+1", slog.LevelWarn + 1, false},
		{"trace", slog.LevelInfo, true},
		{"fatal", slog.LevelInfo, true},
		{"ınfo", slog.LevelInfo, true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, err := logger.ParseLevel(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, logger.ErrInvalidLevel) {
				t.Errorf("err %v does not wrap ErrInvalidLevel", err)
			}
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNewErrors(t *testing.T) {
	t.Parallel()
	if _, _, err := logger.New(nil, logger.Config{Level: "loud"}); !errors.Is(err, logger.ErrInvalidLevel) {
		t.Errorf("level: %v", err)
	}
	if _, _, err := logger.New(nil, logger.Config{Format: "xml"}); !errors.Is(err, logger.ErrInvalidFormat) {
		t.Errorf("format: %v", err)
	}
	l, _, err := logger.New(nil, logger.Config{})
	if err != nil {
		t.Fatal(err)
	}
	l.Info("to nowhere") // nil writer discards
}

func TestOutput(t *testing.T) {
	t.Parallel()
	err := errors.New("boom")
	tests := []struct {
		name string
		cfg  logger.Config
		opts []logger.Option
		want string
	}{
		{
			"json default",
			logger.Config{},
			nil,
			"{\"level\":\"INFO\",\"msg\":\"hi\",\"error\":\"boom\"}\n",
		},
		{
			"text",
			logger.Config{Format: "Text"},
			nil,
			"level=INFO msg=hi error=boom\n",
		},
		{
			"service",
			logger.Config{},
			[]logger.Option{logger.WithService("api", "1.2.3")},
			"{\"level\":\"INFO\",\"msg\":\"hi\",\"service\":\"api\",\"version\":\"1.2.3\",\"error\":\"boom\"}\n",
		},
		{
			"ecs",
			logger.Config{},
			[]logger.Option{logger.WithECS(), logger.WithService("api", "")},
			"{\"log.level\":\"info\",\"message\":\"hi\",\"service.name\":\"api\",\"error.message\":\"boom\"}\n",
		},
		{
			"redactor",
			logger.Config{},
			[]logger.Option{logger.WithRedactor(&redact.Redactor{}), logger.WithECS()},
			"{\"log.level\":\"info\",\"message\":\"hi\",\"error.message\":\"boom\"}\n",
		},
		{"redact", logger.Config{}, []logger.Option{logger.WithReplaceAttr(func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == "error" {
				return slog.String("error", "[redacted]")
			}
			return dropTime(nil, a)
		})}, "{\"level\":\"INFO\",\"msg\":\"hi\",\"error\":\"[redacted]\"}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l, buf, _ := build(t, tt.cfg, tt.opts...)
			l.Info("hi", logger.Err(err))
			if buf.String() != tt.want {
				t.Errorf("got  %q\nwant %q", buf.String(), tt.want)
			}
		})
	}
}

func TestECSTime(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	l, _, _ := logger.New(&buf, logger.Config{}, logger.WithECS())
	l.Info("x")
	if !strings.HasPrefix(buf.String(), "{\"@timestamp\":") {
		t.Errorf("got %q", buf.String())
	}
}

func TestErrNil(t *testing.T) {
	t.Parallel()
	l, buf, _ := build(t, logger.Config{})
	l.Info("x", logger.Err(nil))
	if got, want := buf.String(), "{\"level\":\"INFO\",\"msg\":\"x\",\"error\":null}\n"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestLevelVar(t *testing.T) {
	t.Parallel()
	l, buf, lv := build(t, logger.Config{Level: "warn"})
	l.Info("hidden")
	if buf.Len() != 0 {
		t.Fatalf("info logged at warn: %q", buf.String())
	}
	lv.Set(slog.LevelDebug)
	l.Debug("shown")
	if !strings.Contains(buf.String(), "shown") {
		t.Errorf("debug not logged after SetLevel: %q", buf.String())
	}
}

func TestContextAttrs(t *testing.T) {
	t.Parallel()
	ctx := logger.WithAttrs(context.Background(), slog.String("request_id", "r1"), slog.Attr{})
	ctx2 := logger.WithAttrs(ctx, slog.String("request_id", "r2"), slog.String("job", "j"))
	if got := logger.Attrs(ctx); len(got) != 1 || got[0].Value.String() != "r1" {
		t.Errorf("parent modified: %v", got)
	}
	if got := logger.Attrs(ctx2); len(got) != 2 || got[0].Value.String() != "r2" {
		t.Errorf("child: %v", got)
	}
	if logger.Attrs(context.Background()) != nil {
		t.Error("expected nil")
	}

	tests := []struct {
		name string
		log  func(l *slog.Logger)
		want string
	}{
		{
			"plain", func(l *slog.Logger) { l.InfoContext(ctx2, "m", "k", 1) },
			"{\"level\":\"INFO\",\"msg\":\"m\",\"k\":1,\"request_id\":\"r2\",\"job\":\"j\"}\n",
		},
		{
			"no ctx attrs", func(l *slog.Logger) { l.Info("m") },
			"{\"level\":\"INFO\",\"msg\":\"m\"}\n",
		},
		{
			"group stays top level", func(l *slog.Logger) { l.WithGroup("g").InfoContext(ctx, "m", "k", 1) },
			"{\"level\":\"INFO\",\"msg\":\"m\",\"request_id\":\"r1\",\"g\":{\"k\":1}}\n",
		},
		{"with attrs and group", func(l *slog.Logger) {
			l.With("a", 1).WithGroup("g").With("b", 2).InfoContext(ctx, "m", "k", 3)
		}, "{\"level\":\"INFO\",\"msg\":\"m\",\"request_id\":\"r1\",\"a\":1,\"g\":{\"b\":2,\"k\":3}}\n"},
		{
			"empty group", func(l *slog.Logger) { l.WithGroup("").InfoContext(ctx, "m") },
			"{\"level\":\"INFO\",\"msg\":\"m\",\"request_id\":\"r1\"}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l, buf, _ := build(t, logger.Config{})
			tt.log(l)
			if buf.String() != tt.want {
				t.Errorf("got  %q\nwant %q", buf.String(), tt.want)
			}
		})
	}
}

type traceKey struct{}

func TestTraceIDs(t *testing.T) {
	t.Parallel()
	fn := func(ctx context.Context) (string, string) {
		if ctx.Value(traceKey{}) == nil {
			return "", ""
		}
		return "t1", ""
	}
	l, buf, _ := build(t, logger.Config{}, logger.WithTraceIDs(fn))
	l.Info("none")
	l.InfoContext(context.WithValue(context.Background(), traceKey{}, 1), "some")
	want := "{\"level\":\"INFO\",\"msg\":\"none\"}\n{\"level\":\"INFO\",\"msg\":\"some\",\"trace_id\":\"t1\"}\n"
	if buf.String() != want {
		t.Errorf("got %q", buf.String())
	}
	l, buf, _ = build(t, logger.Config{}, logger.WithECS(), logger.WithTraceIDs(func(context.Context) (string, string) { return "t", "s" }))
	l.WithGroup("g").Info("x")
	if want := "{\"log.level\":\"info\",\"message\":\"x\",\"trace.id\":\"t\",\"span.id\":\"s\"}\n"; buf.String() != want {
		t.Errorf("ecs got %q", buf.String())
	}
}

func TestDiscard(t *testing.T) {
	t.Parallel()
	l := logger.Discard()
	l.Error("x")
	if l.Enabled(context.Background(), slog.LevelError) {
		t.Error("Discard must be disabled")
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }

func TestConcurrent(t *testing.T) {
	t.Parallel()
	var sb syncBuf
	l, _, _ := logger.New(&sb, logger.Config{})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			ctx := logger.WithAttrs(context.Background(), slog.Int("i", i))
			for range 50 {
				l.With("a", 1).WithGroup("g").InfoContext(ctx, "m")
			}
		})
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSuffix(sb.b.String(), "\n"), "\n")
	if len(lines) != 400 {
		t.Fatalf("got %d lines, want 400", len(lines))
	}
	counts := map[float64]int{}
	for _, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid JSON %q: %v", line, err)
		}
		i, ok := m["i"].(float64)
		if !ok {
			t.Fatalf("missing i in %q", line)
		}
		counts[i]++
	}
	for i := range 8 {
		if counts[float64(i)] != 50 {
			t.Errorf("i=%d: %d lines, want 50", i, counts[float64(i)])
		}
	}
}

type secretValuer struct{}

func (secretValuer) LogValue() slog.Value {
	return slog.GroupValue(slog.String("password", "hunter2"), slog.String("user", "ann"))
}

func TestRedactor(t *testing.T) {
	t.Parallel()
	ctx := logger.WithAttrs(context.Background(), slog.String("token", "s3cret"), slog.String("req", "r1"))
	tests := []struct {
		name string
		log  func(l *slog.Logger)
		want string
	}{
		{
			"top level", func(l *slog.Logger) { l.Info("m", "password", "hunter2") },
			"{\"level\":\"INFO\",\"msg\":\"m\",\"password\":\"[REDACTED]\"}\n",
		},
		{
			"with group", func(l *slog.Logger) { l.WithGroup("g").Info("m", "password", "hunter2", "user", "ann") },
			"{\"level\":\"INFO\",\"msg\":\"m\",\"g\":{\"password\":\"[REDACTED]\",\"user\":\"ann\"}}\n",
		},
		{
			"slog.Group", func(l *slog.Logger) { l.Info("m", slog.Group("req", "password", "hunter2", "id", 7)) },
			"{\"level\":\"INFO\",\"msg\":\"m\",\"req\":{\"password\":\"[REDACTED]\",\"id\":7}}\n",
		},
		{
			"log valuer", func(l *slog.Logger) { l.Info("m", "creds", secretValuer{}) },
			"{\"level\":\"INFO\",\"msg\":\"m\",\"creds\":{\"password\":\"[REDACTED]\",\"user\":\"ann\"}}\n",
		},
		{
			"error value", func(l *slog.Logger) { l.Info("m", "err", errors.New("login failed password=hunter2")) },
			"{\"level\":\"INFO\",\"msg\":\"m\",\"err\":\"login failed password=[REDACTED]\"}\n",
		},
		{
			"Err helper", func(l *slog.Logger) { l.Info("m", logger.Err(errors.New("login failed password=hunter2"))) },
			"{\"level\":\"INFO\",\"msg\":\"m\",\"error\":\"login failed password=[REDACTED]\"}\n",
		},
		{
			"message", func(l *slog.Logger) { l.Info("sent Bearer abcdefghijklmnop1234") },
			"{\"level\":\"INFO\",\"msg\":\"sent Bearer [REDACTED]\"}\n",
		},
		{
			"context attr flat", func(l *slog.Logger) { l.InfoContext(ctx, "m") },
			"{\"level\":\"INFO\",\"msg\":\"m\",\"token\":\"[REDACTED]\",\"req\":\"r1\"}\n",
		},
		{"context attr grouped", func(l *slog.Logger) {
			l.With("password", "hunter2").WithGroup("g").InfoContext(ctx, "m", "k", 1)
		}, "{\"level\":\"INFO\",\"msg\":\"m\",\"token\":\"[REDACTED]\",\"req\":\"r1\",\"password\":\"[REDACTED]\",\"g\":{\"k\":1}}\n"},
		{
			"sensitive group name", func(l *slog.Logger) { l.WithGroup("credentials").Info("m", "value", "x") },
			"{\"level\":\"INFO\",\"msg\":\"m\",\"credentials\":{\"value\":\"[REDACTED]\"}}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l, buf, _ := build(t, logger.Config{}, logger.WithRedactor(redact.New()))
			tt.log(l)
			if buf.String() != tt.want {
				t.Errorf("got  %q\nwant %q", buf.String(), tt.want)
			}
		})
	}
}

func FuzzParseLevel(f *testing.F) {
	for _, s := range []string{"", "info", "WARNING", "debug-4", "x", "\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		l, err := logger.ParseLevel(s)
		if err != nil && !errors.Is(err, logger.ErrInvalidLevel) {
			t.Fatalf("unexpected error type: %v", err)
		}
		if err != nil && l != slog.LevelInfo {
			t.Fatalf("level %v with error", l)
		}
	})
}

type countValuer struct{ n *int }

func (c countValuer) LogValue() slog.Value {
	*c.n++
	return slog.IntValue(*c.n)
}

func TestWithLogValuerResolvedOnce(t *testing.T) {
	t.Parallel()
	for _, grouped := range []bool{false, true} {
		var n int
		l, buf, _ := build(t, logger.Config{Format: "json"})
		l = l.With("v", countValuer{&n})
		if grouped {
			l = l.WithGroup("g")
		}
		ctx := logger.WithAttrs(context.Background(), slog.String("req", "r1"))
		for range 3 {
			l.InfoContext(ctx, "m")
		}
		if n != 1 {
			t.Errorf("grouped=%v: valuer called %d times, want 1", grouped, n)
		}
		if got := strings.Count(buf.String(), `"v":1`); got != 3 {
			t.Errorf("grouped=%v: v=1 in %d lines, want 3: %s", grouped, got, buf.String())
		}
	}
}

type failWriter struct{}

var errBoom = errors.New("boom")

func (failWriter) Write([]byte) (int, error) { return 0, errBoom }

func TestHandleErrorWrapped(t *testing.T) {
	t.Parallel()
	for _, grouped := range []bool{false, true} {
		l, _, err := logger.New(failWriter{}, logger.Config{Format: "json"})
		if err != nil {
			t.Fatal(err)
		}
		if grouped {
			l = l.WithGroup("g")
		}
		ctx := logger.WithAttrs(context.Background(), slog.String("req", "r1"))
		rec := slog.NewRecord(time.Time{}, slog.LevelInfo, "m", 0)
		herr := l.Handler().Handle(ctx, rec)
		if !errors.Is(herr, errBoom) || !strings.HasPrefix(herr.Error(), "logger: ") {
			t.Errorf("grouped=%v: err = %v, want wrapped boom", grouped, herr)
		}
	}
}

func TestWithAttrsEmpty(t *testing.T) {
	t.Parallel()
	l, buf, _ := build(t, logger.Config{Format: "json"})
	h := l.Handler()
	if h.WithAttrs(nil) != h {
		t.Error("WithAttrs(nil) should return the same handler")
	}
	l.With().Info("m")
	if !strings.Contains(buf.String(), `"msg":"m"`) {
		t.Errorf("output = %s", buf.String())
	}
}

type groupValuer struct{ n *int }

func (g groupValuer) LogValue() slog.Value {
	*g.n++
	return slog.GroupValue(slog.Int("calls", *g.n), slog.Any("inner", countValuer(g)))
}

func TestWithGroupValuerResolvedOnce(t *testing.T) {
	t.Parallel()
	var n int
	l, buf, _ := build(t, logger.Config{Format: "json"})
	l = l.With("grp", groupValuer{&n}).WithGroup("g")
	ctx := logger.WithAttrs(context.Background(), slog.String("req", "r1"))
	l.InfoContext(ctx, "a")
	l.InfoContext(ctx, "b")
	if n != 2 { // one groupValuer call plus its nested countValuer
		t.Errorf("valuers called %d times in total, want 2", n)
	}
	if !strings.Contains(buf.String(), `"grp":{"calls":1,"inner":2}`) {
		t.Errorf("output = %s", buf.String())
	}
}

func TestParseLevelLenient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want slog.Level
	}{
		{"", slog.LevelInfo},
		{"debug", slog.LevelDebug},
		{" Warning ", slog.LevelWarn},
		{"error", slog.LevelError},
		{"warn+1", slog.LevelWarn + 1},
		{"loud", slog.LevelInfo},
		{"ınfo", slog.LevelInfo},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			if got := logger.ParseLevelLenient(tt.in); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestWithLenientLevel(t *testing.T) {
	t.Parallel()
	if _, _, err := logger.New(nil, logger.Config{Level: "loud"}); !errors.Is(err, logger.ErrInvalidLevel) {
		t.Errorf("strict err = %v", err)
	}
	_, lv, err := logger.New(nil, logger.Config{Level: "loud"}, logger.WithLenientLevel())
	if err != nil || lv.Level() != slog.LevelInfo {
		t.Errorf("lenient: level %v err %v", lv.Level(), err)
	}
}

func TestWithErrorKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []logger.Option
		want string
	}{
		{"default", nil, "error"},
		{"custom", []logger.Option{logger.WithErrorKey("err.msg")}, "err.msg"},
		{"overrides ecs", []logger.Option{logger.WithECS(), logger.WithErrorKey("fault")}, "fault"},
		{"empty keeps ecs", []logger.Option{logger.WithECS(), logger.WithErrorKey("")}, "error.message"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l, buf, _ := build(t, logger.Config{}, tt.opts...)
			l.Error("x", logger.Err(errors.New("boom")))
			var m map[string]any
			if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
				t.Fatal(err)
			}
			if m[tt.want] != "boom" {
				t.Errorf("key %q missing in %s", tt.want, buf)
			}
		})
	}
}

func TestWithErrorKeyGroupUnchanged(t *testing.T) {
	t.Parallel()
	l, buf, _ := build(t, logger.Config{}, logger.WithErrorKey("fault"))
	l.WithGroup("g").Error("x", logger.Err(errors.New("boom")))
	if !strings.Contains(buf.String(), `"g":{"error":"boom"}`) {
		t.Errorf("got %s", buf)
	}
}

func TestWithMaxCorrelationLen(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		max   int
		in    string
		trace string
		want  string
	}{
		{"no cap", 0, "abcdef", "", "abcdef"},
		{"under", 10, "abc", "", "abc"},
		{"exact", 3, "abc", "", "abc"},
		{"ascii cut", 3, "abcdef", "", "abc"},
		{"boundary kept", 4, "abéé", "", "abé"},
		{"mid rune backs up", 3, "abé", "", "ab"},
		{"tiny cap", 1, "é", "", ""},
		{"trace capped", 2, "ok", "trace-123", "ok"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			opts := []logger.Option{logger.WithMaxCorrelationLen(tt.max)}
			if tt.trace != "" {
				opts = append(opts, logger.WithTraceIDs(func(context.Context) (string, string) { return tt.trace, "" }))
			}
			l, buf, _ := build(t, logger.Config{}, opts...)
			ctx := logger.WithAttrs(context.Background(), slog.String("request_id", tt.in), slog.Int("n", 123456))
			l.InfoContext(ctx, "x")
			var m map[string]any
			if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
				t.Fatal(err)
			}
			if m["request_id"] != tt.want {
				t.Errorf("request_id = %q, want %q", m["request_id"], tt.want)
			}
			if got, _ := m["request_id"].(string); !utf8.ValidString(got) {
				t.Error("invalid UTF-8")
			}
			if m["n"] != float64(123456) {
				t.Errorf("non-string changed: %v", m["n"])
			}
			if tt.trace != "" && m["trace_id"] != "tr" {
				t.Errorf("trace_id = %v", m["trace_id"])
			}
		})
	}
}
