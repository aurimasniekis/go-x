package core_test

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

const eventChannel = 9

// subscribe opens a subscription against the fake and returns the
// subscribe params the client sent.
func subscribe(t *testing.T, c *core.Client, fake *fakecore.Core, req core.SubscribeRequest) (*core.Subscription, json.RawMessage) {
	t.Helper()
	type res struct {
		s   *core.Subscription
		err error
	}
	done := make(chan res, 1)
	go func() {
		s, err := c.Subscribe(t.Context(), req)
		done <- res{s, err}
	}()
	r := next(t, fake)
	if err := fake.Reply(r, map[string]any{
		"seq": 41, "channel": eventChannel, "terminals": []json.RawMessage{json.RawMessage(terminalJSON)},
	}); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("Subscribe: %v", got.err)
	}
	return got.s, r.Params
}

func TestSubscribe(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	req := core.SubscribeRequest{Terminal: "t7", ChildrenOf: "t1", Labels: map[string]string{"role": "review"}, Docs: []string{"app.*"}}
	s, params := subscribe(t, c, fake, req)
	mustJSON(t, params, `{"terminal":"t7","children_of":"t1","labels":{"role":"review"},"docs":["app.*"]}`)
	req.Labels["role"] = "changed"
	snap := s.Snapshot()
	if snap.Seq != 41 || len(snap.Terminals) != 1 || snap.Terminals[0].Address != "t7" || snap.Labels["role"] != "review" {
		t.Fatalf("snapshot %+v", snap)
	}

	// Lines split across frames, several lines per frame, an empty line,
	// a line that is not JSON and an unknown notification are handled.
	lines := strings.Join([]string{
		`{"jsonrpc":"2.0","method":"event","params":{"seq":42,"type":"status","terminal":"t7","data":{"status":{"state":"working"},"records":{},"reported":true,"status_ms":5}}}`,
		``,
		`not json`,
		`{"jsonrpc":"2.0","method":"other","params":{}}`,
		`{"jsonrpc":"2.0","method":"heartbeat","params":{"seq":42}}`,
		`{"jsonrpc":"2.0","method":"event","params":{"seq":43,"type":"doc","machine":"box","data":{"name":"app.x","version":2}}}`,
		`{"jsonrpc":"2.0","method":"event","params":{"seq":44,"type":"future","terminal":"t7","data":[1]}}`,
		`{"jsonrpc":"2.0","method":"missed","params":{"seq":57,"terminals":[]}}`,
	}, "\n") + "\n"
	for chunk := range slicesChunk([]byte(lines), 17) {
		send := append([]byte(nil), chunk...)
		if err := fake.Send(eventChannel, wire.Data, send); err != nil {
			t.Fatal(err)
		}
	}
	want := []func(e core.Event) bool{
		func(e core.Event) bool {
			return e.Type == core.EventStatus && e.Seq == 42 && e.Terminal == "t7" && e.Status.Status.State == core.StatusWorking && *e.Status.StatusMS == 5
		},
		func(e core.Event) bool { return e.Type == core.EventHeartbeat && e.Seq == 42 },
		func(e core.Event) bool {
			return e.Type == core.EventDoc && e.Machine == "box" && e.Doc.Name == "app.x" && e.Doc.Version == 2 && e.Terminal == ""
		},
		func(e core.Event) bool { return e.Type == "future" && string(e.Data) == "[1]" },
		func(e core.Event) bool {
			return e.Type == core.EventMissed && e.Missed.Seq == 57 && e.Missed.Terminals != nil && e.Missed.Labels["role"] == "review"
		},
	}
	for i, ok := range want {
		e, err := s.Next(t.Context())
		if err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
		if !ok(e) {
			t.Fatalf("event %d: %+v", i, e)
		}
	}
	// Every DATA byte was returned as credit.
	total := 0
	for total < len(lines) {
		f := frame(t, fake)
		if f.Kind != wire.Credit || f.Channel != eventChannel {
			t.Fatalf("frame %+v", f)
		}
		total += int(binary.LittleEndian.Uint32(f.Payload))
	}
	if total != len(lines) {
		t.Fatalf("credit %d, want %d", total, len(lines))
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if f := frame(t, fake); f.Kind != wire.Close {
		t.Fatalf("frame %+v", f)
	}
	if _, err := s.Next(t.Context()); !errors.Is(err, core.ErrClosed) {
		t.Fatalf("next after close: %v", err)
	}
}

func slicesChunk(b []byte, n int) func(func([]byte) bool) {
	return func(yield func([]byte) bool) {
		for len(b) > 0 {
			k := min(n, len(b))
			if !yield(b[:k]) {
				return
			}
			b = b[k:]
		}
	}
}

func TestSubscriptionAll(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	s, _ := subscribe(t, c, fake, core.SubscribeRequest{})
	for _, seq := range []int{42, 43, 44} {
		if err := fake.Event(eventChannel, "event", map[string]any{"seq": seq, "type": "title", "terminal": "t7", "data": map[string]string{"title": "x"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := fake.Send(eventChannel, wire.Close, nil); err != nil {
		t.Fatal(err)
	}
	var seqs []uint64
	for e, err := range s.All(t.Context()) {
		if err != nil {
			t.Fatal(err)
		}
		if *e.Title != "x" {
			t.Fatalf("%+v", e)
		}
		seqs = append(seqs, e.Seq)
	}
	if len(seqs) != 3 || seqs[2] != 44 {
		t.Fatalf("seqs %v", seqs)
	}
}

func TestSubscriptionAllStopsEarlyAndOnError(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	s, _ := subscribe(t, c, fake, core.SubscribeRequest{})
	for range 2 {
		if err := fake.Event(eventChannel, "heartbeat", map[string]any{"seq": 1}); err != nil {
			t.Fatal(err)
		}
	}
	for _, err := range s.All(t.Context()) {
		if err != nil {
			t.Fatal(err)
		}
		break
	}
	_ = fake.Close()
	var errs []error
	for _, err := range s.All(t.Context()) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) != 1 || !errors.Is(errs[0], core.ErrConnectionLost) {
		t.Fatalf("errs %v", errs)
	}
}

func TestSubscribeErrors(t *testing.T) {
	t.Parallel()
	c, _ := newClient(t, fakecore.Hello{}, func(f *fakecore.Core, r fakecore.Request) bool {
		if bytes.Contains(r.Params, []byte(`"plain"`)) {
			_ = f.Reply(r, map[string]any{"seq": 1, "terminals": []any{}})
		} else {
			_ = f.ReplyError(r, fakecore.RPCError{Kind: "not_found", Message: "no"})
		}
		return true
	})
	if _, err := c.Subscribe(t.Context(), core.SubscribeRequest{Terminal: "t1"}); core.KindOf(err) != core.KindNotFound {
		t.Errorf("not found: %v", err)
	}
	if _, err := c.Subscribe(t.Context(), core.SubscribeRequest{Terminal: "plain"}); !errors.Is(err, core.ErrProtocol) {
		t.Errorf("no channel: %v", err)
	}
	c2, _ := newClient(t, fakecore.Hello{Methods: []string{"hello"}}, nil)
	if _, err := c2.Subscribe(t.Context(), core.SubscribeRequest{}); !errors.Is(err, core.ErrUnsupported) {
		t.Errorf("unsupported: %v", err)
	}
}

func TestSubscriptionEnd(t *testing.T) {
	t.Parallel()
	c, fake := newClient(t, fakecore.Hello{}, nil)
	s, _ := subscribe(t, c, fake, core.SubscribeRequest{})
	if err := fake.Send(eventChannel, wire.Close, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Next(t.Context()); !errors.Is(err, io.EOF) {
		t.Fatalf("next: %v", err)
	}
}
