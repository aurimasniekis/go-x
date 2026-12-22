package natsoutbox_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/natsoutbox"
	"github.com/aurimasniekis/go-x/natsoutbox/natsoutboxtest"
	"github.com/aurimasniekis/go-x/outbox"
)

func message() outbox.Message {
	return outbox.Message{ID: "evt_1", Subject: "orders.created", Payload: []byte("body")}
}

func newPublisher(tb testing.TB, js natsoutbox.JetStream, opts ...natsoutbox.Option) *natsoutbox.Publisher {
	tb.Helper()
	p, err := natsoutbox.New(js, opts...)
	if err != nil {
		tb.Fatal(err)
	}
	return p
}

func TestPublish(t *testing.T) {
	t.Parallel()
	js := &natsoutboxtest.JetStream{}
	var acks []bool
	p := newPublisher(t, js,
		natsoutbox.WithStream(natsoutboxtest.DefaultStream),
		natsoutbox.WithAckHook(func(_ context.Context, _ outbox.Message, a jetstream.PubAck) {
			acks = append(acks, a.Duplicate)
		}),
		natsoutbox.WithAckHook(nil), natsoutbox.WithSubject(nil), nil,
	)
	m := message()
	m.Headers = map[string]string{
		"Content-Type": "application/json",
		"nats-msg-id":  "spoofed",
		"Nats-Msg-Id":  "spoofed",

		"nats-expected-stream": "OTHER",
	}
	for range 2 {
		if err := p.Publish(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	got := js.Messages()
	if len(got) != 1 {
		t.Fatalf("stored %d messages, want 1 (deduplicated by Nats-Msg-Id)", len(got))
	}
	want := &nats.Msg{
		Subject: "orders.created",
		Header: nats.Header{
			"Content-Type":         {"application/json"},
			"Nats-Msg-Id":          {"evt_1"},
			"Nats-Expected-Stream": {"EVENTS"},
		},
		Data: []byte("body"),
	}
	if diff := cmp.Diff([]any{want.Subject, want.Header, want.Data}, []any{got[0].Subject, got[0].Header, got[0].Data}); diff != "" {
		t.Errorf("message (-want +got):\n%s", diff)
	}
	if !slices.Equal(acks, []bool{false, true}) {
		t.Errorf("duplicate flags = %v, want [false true]", acks)
	}
	if len(m.Headers) != 4 {
		t.Errorf("Publish changed the message's headers: %v", m.Headers)
	}
}

// ackFunc is a JetStream that answers with fixed values.
type ackFunc func(context.Context) (*jetstream.PubAck, error)

func (f ackFunc) PublishMsg(ctx context.Context, _ *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	return f(ctx)
}

func TestPublishErrors(t *testing.T) {
	t.Parallel()
	answer := func(a *jetstream.PubAck, err error) natsoutbox.JetStream {
		return ackFunc(func(context.Context) (*jetstream.PubAck, error) { return a, err })
	}
	fail := func(err error) natsoutbox.JetStream { return answer(nil, err) }
	errLookup := errors.New("lookup failed")
	tests := []struct {
		name      string
		js        natsoutbox.JetStream
		opts      []natsoutbox.Option
		edit      func(*outbox.Message)
		want      error
		permanent bool
	}{
		{name: "bad subject", edit: func(m *outbox.Message) { m.Subject = "a..b" }, want: natsoutbox.ErrInvalidSubject, permanent: true},
		{name: "wildcard subject", edit: func(m *outbox.Message) { m.Subject = "a.>" }, want: natsoutbox.ErrInvalidSubject, permanent: true},
		{name: "no ID", edit: func(m *outbox.Message) { m.ID = "" }, want: natsoutbox.ErrInvalidMessage, permanent: true},
		{name: "ID with line break", edit: func(m *outbox.Message) { m.ID = "a\r\nb" }, want: natsoutbox.ErrInvalidMessage, permanent: true},
		{name: "ID with space around", edit: func(m *outbox.Message) { m.ID = " a" }, want: natsoutbox.ErrInvalidMessage, permanent: true},
		{name: "bad header name", edit: func(m *outbox.Message) { m.Headers = map[string]string{"a b": "v"} }, want: natsoutbox.ErrInvalidMessage, permanent: true},
		{name: "empty header name", edit: func(m *outbox.Message) { m.Headers = map[string]string{"": "v"} }, want: natsoutbox.ErrInvalidMessage, permanent: true},
		{name: "bad header value", edit: func(m *outbox.Message) { m.Headers = map[string]string{"X": "a\nb"} }, want: natsoutbox.ErrInvalidMessage, permanent: true},
		{name: "subject func rejects", opts: []natsoutbox.Option{natsoutbox.WithSubject(func(outbox.Message) (string, error) {
			return "", natsoutbox.ErrInvalidSubject
		})}, want: natsoutbox.ErrInvalidSubject, permanent: true},
		{name: "subject func fails", opts: []natsoutbox.Option{natsoutbox.WithSubject(func(outbox.Message) (string, error) {
			return "", errLookup
		})}, want: errLookup},
		{name: "server payload limit", js: fail(nats.ErrMaxPayload), want: natsoutbox.ErrPayloadTooLarge, permanent: true},
		{name: "stream size limit", js: fail(fmt.Errorf("nats: %w", &jetstream.APIError{ErrorCode: 10054})), want: natsoutbox.ErrPayloadTooLarge, permanent: true},
		{name: "client bad subject", js: fail(nats.ErrBadSubject), want: nats.ErrBadSubject, permanent: true},
		{name: "marked by implementation", js: fail(backoff.Permanent(errLookup)), want: errLookup, permanent: true},
		{name: "no stream", js: fail(jetstream.ErrNoStreamResponse), want: jetstream.ErrNoStreamResponse},
		{name: "no responders", js: fail(nats.ErrNoResponders), want: nats.ErrNoResponders},
		{name: "connection closed", js: fail(nats.ErrConnectionClosed), want: nats.ErrConnectionClosed},
		{name: "disconnected buffer full", js: fail(nats.ErrReconnectBufExceeded), want: nats.ErrReconnectBufExceeded},
		{name: "client timeout", js: fail(nats.ErrTimeout), want: natsoutbox.ErrAckTimeout},
		{name: "other API error", js: fail(&jetstream.APIError{ErrorCode: 10077}), want: nil},
		{name: "no ack", js: answer(nil, nil), want: natsoutbox.ErrUnexpectedAck},
		{name: "ack without stream", js: answer(&jetstream.PubAck{}, nil), want: natsoutbox.ErrUnexpectedAck},
		{name: "ack from another stream", js: answer(&jetstream.PubAck{Stream: "B"}, nil), opts: []natsoutbox.Option{natsoutbox.WithStream("A")}, want: natsoutbox.ErrUnexpectedAck},
		{name: "stream refuses", js: &natsoutboxtest.JetStream{Stream: "B"}, opts: []natsoutbox.Option{natsoutbox.WithStream("A")}, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			js := tt.js
			if js == nil {
				js = &natsoutboxtest.JetStream{}
			}
			m := message()
			if tt.edit != nil {
				tt.edit(&m)
			}
			err := newPublisher(t, js, tt.opts...).Publish(t.Context(), m)
			if err == nil {
				t.Fatal("Publish = nil, want an error")
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("Publish = %v, want %v", err, tt.want)
			}
			if got := natsoutbox.IsPermanent(err); got != tt.permanent {
				t.Errorf("IsPermanent(%v) = %v, want %v", err, got, tt.permanent)
			}
			if got := backoff.IsPermanent(err); got != tt.permanent {
				t.Errorf("backoff.IsPermanent(%v) = %v, want %v", err, got, tt.permanent)
			}
		})
	}
}

func TestIsPermanentRaw(t *testing.T) {
	t.Parallel()
	if natsoutbox.IsPermanent(nil) {
		t.Error("IsPermanent(nil) = true")
	}
	if !natsoutbox.IsPermanent(nats.ErrMaxPayload) {
		t.Error("IsPermanent(nats.ErrMaxPayload) = false")
	}
}

func TestAckWait(t *testing.T) {
	t.Parallel()
	js := &natsoutboxtest.JetStream{}
	js.Stall(true)

	t.Run("ack wait expires", func(t *testing.T) {
		t.Parallel()
		err := newPublisher(t, js, natsoutbox.WithAckWait(time.Millisecond)).Publish(t.Context(), message())
		if !errors.Is(err, natsoutbox.ErrAckTimeout) || !errors.Is(err, context.DeadlineExceeded) || natsoutbox.IsPermanent(err) {
			t.Errorf("Publish = %v, want a temporary ErrAckTimeout", err)
		}
	})
	t.Run("the context ends first", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := newPublisher(t, js).Publish(ctx, message())
		if !errors.Is(err, context.Canceled) || errors.Is(err, natsoutbox.ErrAckTimeout) {
			t.Errorf("Publish = %v, want the context's error", err)
		}
	})
	t.Run("the deadline is the ack wait", func(t *testing.T) {
		t.Parallel()
		var left time.Duration
		p := newPublisher(t, ackFunc(func(ctx context.Context) (*jetstream.PubAck, error) {
			d, _ := ctx.Deadline()
			left = time.Until(d)
			return &jetstream.PubAck{Stream: "A"}, nil
		}), natsoutbox.WithAckWait(time.Hour))
		if err := p.Publish(t.Context(), message()); err != nil {
			t.Fatal(err)
		}
		if left < 50*time.Minute || left > time.Hour {
			t.Errorf("deadline in %v, want about an hour", left)
		}
	})
}

func TestConcurrentPublish(t *testing.T) {
	t.Parallel()
	js := &natsoutboxtest.JetStream{}
	p := newPublisher(t, js)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			m := message()
			m.ID = fmt.Sprint("evt_", i%8)
			if err := p.Publish(t.Context(), m); err != nil {
				t.Error(err)
			}
			_ = js.Messages()
		})
	}
	wg.Wait()
	if n := len(js.Messages()); n != 8 {
		t.Errorf("stored %d, want 8", n)
	}
}

func TestRelay(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := outbox.Install(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := outbox.Enqueue(t.Context(), tx, outbox.Message{Subject: "orders.created", Payload: []byte("1")}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	js := &natsoutboxtest.JetStream{}
	js.LoseAcks(1)
	relay, err := outbox.NewRelay(db, newPublisher(t, js),
		outbox.WithPolicy(backoff.Policy{Base: time.Nanosecond, Max: time.Nanosecond}),
		outbox.WithClock(&stepClock{now: time.Now()}))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][2]int{{0, 1}, {1, 0}} {
		published, failed, err := relay.Once(t.Context())
		if err != nil || published != want[0] || failed != want[1] {
			t.Fatalf("round %d = (%d, %d, %v), want %v", i, published, failed, err, want)
		}
	}
	if n := len(js.Messages()); n != 1 {
		t.Errorf("stored %d, want 1: the republish after a lost ack is a duplicate", n)
	}
}

func TestOptions(t *testing.T) {
	t.Parallel()
	js := &natsoutboxtest.JetStream{}
	tests := []struct {
		name string
		make func() (*natsoutbox.Publisher, error)
	}{
		{"nil JetStream", func() (*natsoutbox.Publisher, error) { return natsoutbox.New(nil) }},
		{"ack wait", func() (*natsoutbox.Publisher, error) { return natsoutbox.New(js, natsoutbox.WithAckWait(0)) }},
		{"creds without Connect", func() (*natsoutbox.Publisher, error) { return natsoutbox.New(js, natsoutbox.WithCredsFile("x")) }},
		{"nats options without Connect", func() (*natsoutbox.Publisher, error) {
			return natsoutbox.New(js, natsoutbox.WithNATSOptions(nats.Name("x")))
		}},
		{"nil connection", func() (*natsoutbox.Publisher, error) { return natsoutbox.NewFromConn(nil) }},
		{"empty URL", func() (*natsoutbox.Publisher, error) { return natsoutbox.Connect(t.Context(), " ") }},
		{"Connect ack wait", func() (*natsoutbox.Publisher, error) {
			return natsoutbox.Connect(t.Context(), "nats://example.invalid", natsoutbox.WithAckWait(-1))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := tt.make(); !errors.Is(err, natsoutbox.ErrInvalidOption) {
				t.Errorf("err = %v, want ErrInvalidOption", err)
			}
		})
	}
}

// The tests below run the real nats.go client against an in-memory server.

func connect(tb testing.TB, s *fakeServer, opts ...natsoutbox.Option) *natsoutbox.Publisher {
	tb.Helper()
	opts = append(opts, natsoutbox.WithNATSOptions(nats.InProcessServer(s), nats.MaxReconnects(0)))
	p, err := natsoutbox.Connect(tb.Context(), "nats://fake.invalid:4222", opts...)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(p.Close)
	return p
}

func TestConnectPublish(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := connect(t, s, natsoutbox.WithStream("EVENTS"))
	if err := p.Publish(t.Context(), message()); err != nil {
		t.Fatal(err)
	}
	pubs := s.published()
	if len(pubs) != 1 || !strings.Contains(pubs[0], "Nats-Msg-Id: evt_1\r\n") ||
		!strings.Contains(pubs[0], "Nats-Expected-Stream: EVENTS\r\n") || !strings.HasSuffix(pubs[0], "\r\nbody") {
		t.Errorf("wire = %q", pubs)
	}

	big := message()
	big.Payload = make([]byte, 2048)
	if err := p.Publish(t.Context(), big); !errors.Is(err, natsoutbox.ErrPayloadTooLarge) || !natsoutbox.IsPermanent(err) {
		t.Errorf("large publish = %v, want a permanent ErrPayloadTooLarge", err)
	}

	p.Close()
	p.Close()
	if err := p.Publish(t.Context(), message()); !errors.Is(err, nats.ErrConnectionClosed) || natsoutbox.IsPermanent(err) {
		t.Errorf("publish after Close = %v, want a temporary ErrConnectionClosed", err)
	}
}

func TestConnectServerAnswers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, reply string
		want        error
		permanent   bool
	}{
		{name: "no responders", reply: "", want: jetstream.ErrNoStreamResponse},
		{name: "silence", reply: "-", want: natsoutbox.ErrAckTimeout},
		{name: "garbage", reply: "nope", want: jetstream.ErrInvalidJSAck},
		{name: "too large for the stream", reply: `{"error":{"code":400,"err_code":10054,"description":"message size exceeds maximum allowed"}}`, want: natsoutbox.ErrPayloadTooLarge, permanent: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			s.ack = func(string) string { return tt.reply }
			wait := natsoutbox.DefaultAckWait
			if tt.reply == "-" {
				wait = 20 * time.Millisecond
			}
			err := connect(t, s, natsoutbox.WithAckWait(wait)).Publish(t.Context(), message())
			if !errors.Is(err, tt.want) || natsoutbox.IsPermanent(err) != tt.permanent {
				t.Errorf("Publish = %v (permanent %v), want %v (permanent %v)", err, natsoutbox.IsPermanent(err), tt.want, tt.permanent)
			}
		})
	}
}

func TestConnectCredsFile(t *testing.T) {
	t.Parallel()
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := user.Seed()
	if err != nil {
		t.Fatal(err)
	}
	// The client sends the JWT as it is; only the server would verify it.
	path := filepath.Join(t.TempDir(), "user.creds")
	creds := fmt.Sprintf("-----BEGIN NATS USER JWT-----\ntest.jwt.value\n------END NATS USER JWT------\n\n"+
		"-----BEGIN USER NKEY SEED-----\n%s\n------END USER NKEY SEED------\n", seed)
	if err := os.WriteFile(path, []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newServer(t)
	s.nonce = "nonce"
	connect(t, s, natsoutbox.WithCredsFile(path))
	got := s.connectInfo()
	if got["jwt"] != "test.jwt.value" || got["sig"] == nil || got["sig"] == "" {
		t.Errorf("CONNECT jwt = %v, sig present = %v", got["jwt"], got["sig"] != nil)
	}

	_, err = natsoutbox.Connect(t.Context(), "nats://fake.invalid:4222",
		natsoutbox.WithCredsFile(path+".missing"), natsoutbox.WithNATSOptions(nats.InProcessServer(s)))
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing creds file: %v, want os.ErrNotExist", err)
	}
}

func TestNewFromConn(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	nc, err := nats.Connect("nats://fake.invalid:4222", nats.InProcessServer(s), nats.MaxReconnects(0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	p, err := natsoutbox.NewFromConn(nc)
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	if nc.IsClosed() {
		t.Fatal("Close closed the application's connection")
	}
	if err := p.Publish(t.Context(), message()); err != nil {
		t.Fatal(err)
	}
}

// stalledServer never completes a connection until released.
type stalledServer struct {
	release chan struct{}
	s       *fakeServer
}

func (s stalledServer) InProcessConn() (net.Conn, error) {
	<-s.release
	return s.s.InProcessConn()
}

func TestConnectContext(t *testing.T) {
	t.Parallel()
	s := stalledServer{release: make(chan struct{}), s: newServer(t)}
	t.Cleanup(func() { close(s.release) })
	opt := natsoutbox.WithNATSOptions(nats.InProcessServer(s), nats.MaxReconnects(0))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := natsoutbox.Connect(ctx, "nats://fake.invalid:4222", opt); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Connect = %v, want the deadline", err)
	}
	if _, err := natsoutbox.Connect(ctx, "nats://fake.invalid:4222", opt); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Connect with an ended context = %v, want the deadline", err)
	}
}
