package audit_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/audit/audittest"
)

// lockedBuffer is a bytes.Buffer safe for the concurrent conformance case.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(b.buf.Bytes()))
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out
}

// readDefault decodes lines written with the default layout.
func readDefault(lines []string) ([]audit.Event, error) {
	evs := make([]audit.Event, 0, len(lines))
	for _, l := range lines {
		var rec struct {
			Time  time.Time   `json:"time"`
			Audit audit.Event `json:"audit"`
		}
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			return nil, fmt.Errorf("decode %s: %w", l, err)
		}
		rec.Audit.Time = rec.Time
		evs = append(evs, rec.Audit)
	}
	return evs, nil
}

// readECS decodes lines written with WithECS.
func readECS(lines []string) ([]audit.Event, error) {
	evs := make([]audit.Event, 0, len(lines))
	for _, l := range lines {
		var m map[string]any
		dec := json.NewDecoder(strings.NewReader(l))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			return nil, fmt.Errorf("decode %s: %w", l, err)
		}
		s := func(k string) string { v, _ := m[k].(string); return v }
		if s("event.kind") != "event" {
			return nil, fmt.Errorf("event.kind missing in %s", l)
		}
		var e audit.Event
		if ts := s("time"); ts != "" {
			t, err := time.Parse(time.RFC3339Nano, ts)
			if err != nil {
				return nil, fmt.Errorf("time: %w", err)
			}
			e.Time = t
		}
		e.ID, e.Action, e.Reason = s("event.id"), s("event.action"), s("event.reason")
		e.Outcome = audit.Outcome(s("event.outcome"))
		if o := s("audit.outcome"); o != "" {
			e.Outcome = audit.Outcome(o)
		}
		e.Actor = audit.Actor{
			Kind: s("audit.actor.kind"), ID: s("user.id") + s("service.id"), Name: s("user.name") + s("service.name"),
			Via: s("audit.actor.via"), Run: s("audit.actor.run"), Channel: s("audit.actor.channel"),
		}
		e.Target = audit.Target{Kind: s("audit.target.kind"), ID: s("audit.target.id"), Name: s("audit.target.name")}
		e.Meta = audit.Meta{
			RequestID: s("http.request.id"), CorrelationID: s("audit.correlation_id"),
			UserAgent: s("user_agent.original"), Via: s("audit.via"),
		}
		if ip := s("client.ip"); ip != "" {
			a, err := netip.ParseAddr(ip)
			if err != nil {
				return nil, fmt.Errorf("client.ip: %w", err)
			}
			e.Meta.IP = a
		}
		if d, ok := m["audit.details"].(map[string]any); ok {
			e.Details = d
		}
		evs = append(evs, e)
	}
	return evs, nil
}

func TestSlogSinkConformance(t *testing.T) {
	t.Parallel()
	layouts := []struct {
		name string
		opts []audit.SlogOption
		read func([]string) ([]audit.Event, error)
	}{
		{"default", nil, readDefault},
		{"ecs", []audit.SlogOption{audit.WithECS()}, readECS},
	}
	for _, l := range layouts {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			audittest.Run(t, func(*testing.T) audittest.Harness {
				buf := &lockedBuffer{}
				// A Warn minimum level must not hide audit events.
				logger := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
				return audittest.Harness{
					Sink:   audit.NewSlogSink(logger, l.opts...),
					Events: func(context.Context) ([]audit.Event, error) { return l.read(buf.lines()) },
				}
			})
		})
	}
}

func TestSlogSinkRecordTxUnsupported(t *testing.T) {
	t.Parallel()
	buf := &lockedBuffer{}
	sink := audit.NewSlogSink(slog.New(slog.NewJSONHandler(buf, nil)))
	ev := audit.Event{Action: "a.b"}
	cases := []struct {
		name string
		do   func() error
	}{
		{"recorder", func() error { return audit.New(sink).RecordTx(t.Context(), nil, ev) }},
		{"tee", func() error {
			ts, ok := audit.Tee(sink, &audit.MemorySink{}).(audit.TxSink)
			if !ok {
				return errors.New("tee is not a TxSink")
			}
			return ts.WriteTx(t.Context(), nil, ev)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if err := c.do(); !errors.Is(err, audit.ErrTxUnsupported) {
				t.Errorf("err = %v, want ErrTxUnsupported", err)
			}
		})
	}
	if l := buf.lines(); len(l) != 0 {
		t.Errorf("lines = %q, want none", l)
	}
}

func TestSlogSinkLayout(t *testing.T) {
	t.Parallel()
	ev := audit.Event{
		ID: "01J0000000000000000000000A", Time: fixedNow(), Action: "user.login", Outcome: audit.OutcomeSuccess,
		Actor: audit.Actor{Kind: audit.KindUser, ID: "u1"},
	}
	tests := []struct {
		name string
		opts []audit.SlogOption
		ev   audit.Event
		want string
	}{
		{
			"default", nil, ev,
			`{"time":"2026-05-06T07:08:09Z","level":"INFO","msg":"audit","service":"api","audit":{"id":"01J0000000000000000000000A","action":"user.login","outcome":"success","actor":{"kind":"user","id":"u1"}}}`,
		},
		{
			"level and message",
			[]audit.SlogOption{audit.WithSlogLevel(slog.LevelWarn), audit.WithSlogMessage("audit event"), audit.WithSlogMessage("")},
			ev,
			`{"time":"2026-05-06T07:08:09Z","level":"WARN","msg":"audit event","service":"api","audit":{"id":"01J0000000000000000000000A","action":"user.login","outcome":"success","actor":{"kind":"user","id":"u1"}}}`,
		},
		{
			"ecs success",
			[]audit.SlogOption{audit.WithECS()},
			ev,
			`{"time":"2026-05-06T07:08:09Z","level":"INFO","msg":"audit","service":"api","event.kind":"event","event.id":"01J0000000000000000000000A","event.action":"user.login","event.outcome":"success","audit.actor.kind":"user","user.id":"u1"}`,
		},
		{
			"ecs failure",
			[]audit.SlogOption{audit.WithECS()},
			audit.Event{Action: "user.login", Outcome: audit.OutcomeFailure},
			`{"level":"INFO","msg":"audit","service":"api","event.kind":"event","event.action":"user.login","event.outcome":"failure"}`,
		},
		{
			"ecs unknown outcome",
			[]audit.SlogOption{audit.WithECS()},
			audit.Event{Action: "user.login", Outcome: "partial"},
			`{"level":"INFO","msg":"audit","service":"api","event.kind":"event","event.action":"user.login","audit.outcome":"partial"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&buf, nil)).With("service", "api")
			if err := audit.NewSlogSink(logger, tt.opts...).Write(t.Context(), tt.ev); err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(buf.String()); got != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

type failingHandler struct{ slog.Handler }

func (failingHandler) Handle(context.Context, slog.Record) error { return errors.New("pipe closed") }

func TestSlogSinkErrors(t *testing.T) {
	t.Parallel()
	err := audit.NewSlogSink(slog.New(failingHandler{slog.DiscardHandler})).Write(t.Context(), audit.Event{Action: "a.b"})
	if err == nil || !strings.Contains(err.Error(), "pipe closed") {
		t.Errorf("Write error = %v", err)
	}
	var zero audit.SlogSink
	var nilSink *audit.SlogSink
	for _, s := range []*audit.SlogSink{audit.NewSlogSink(nil), &zero, nilSink} {
		if err := s.Write(t.Context(), audit.Event{Action: "a.b"}); err != nil {
			t.Errorf("discarding sink Write = %v", err)
		}
	}
}

func TestECSServiceActor(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{audit.KindService, audit.KindSystem} {
		var buf bytes.Buffer
		sink := audit.NewSlogSink(slog.New(slog.NewJSONHandler(&buf, nil)), audit.WithECS())
		e := audit.Event{
			ID: "i", Action: "a.b", Outcome: audit.OutcomeSuccess,
			Actor: audit.Actor{Kind: kind, ID: "x", Name: "n"},
		}
		if err := sink.Write(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		out := buf.String()
		if !strings.Contains(out, `"service.id":"x"`) ||
			!strings.Contains(out, `"service.name":"n"`) ||
			strings.Contains(out, "user.id") {
			t.Errorf("%s actor: %s", kind, out)
		}
	}
}
