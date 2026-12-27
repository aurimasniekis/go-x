package webhook_test

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/webhook"
)

// settings stands in for an application's network rules.
type settings struct {
	mu    sync.Mutex
	p     netpolicy.Policy
	err   error
	panic bool
	calls int
}

func (s *settings) policy(context.Context) (netpolicy.Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.panic {
		panic("settings-panic-text")
	}
	return s.p, s.err
}

func (s *settings) set(p netpolicy.Policy, err error, panics bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.p, s.err, s.panic = p, err, panics
}

// strict refuses the loopback address a name resolves to, but not the URL.
func strict() netpolicy.Policy {
	return netpolicy.Policy{AllowHTTP: func(string) bool { return true }}
}

// counting is a receiver that counts its connections.
type counting struct {
	url                        string
	requests, opened, finished atomic.Int64
	status                     atomic.Int64
	proto                      atomic.Int64
}

func newCounting(t *testing.T, useTLS bool) (*counting, *x509.Certificate) {
	t.Helper()
	c := &counting{}
	c.status.Store(http.StatusOK)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c.proto.Store(int64(req.ProtoMajor))
		c.requests.Add(1)
		w.WriteHeader(int(c.status.Load()))
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			c.opened.Add(1)
		case http.StateClosed:
			c.finished.Add(1)
		default:
		}
	}
	if useTLS {
		srv.EnableHTTP2 = true
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	// A name, so that a strict policy refuses it only when connecting.
	c.url = strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	if useTLS {
		c.url = srv.URL // the certificate does not name localhost
		return c, srv.Certificate()
	}
	return c, nil
}

func newPolicyFixture(t *testing.T) (*fixture, *settings) {
	t.Helper()
	s := &settings{p: local()}
	f := newFixture(t)
	// The policy of New allows nothing local, so the function replaced it.
	f.hooks = f.open(t, netpolicy.Policy{}, webhook.WithNetworkPolicy(s.policy))
	return f, s
}

func TestNetworkPolicyTightened(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		to    netpolicy.Policy
		class string
	}{
		{"url refused", netpolicy.Policy{}, "url not allowed"},
		{"address refused", strict(), "address not allowed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, s := newPolicyFixture(t)
			r, _ := newCounting(t, false)
			f.endpoint(t, r.url)

			// An allowed send first: its connection must not be used again.
			f.enqueue(t, webhook.Event{Type: "a"})
			f.drain(t, 1)
			// A second delivery waits, and fails once for a retry.
			r.status.Store(http.StatusInternalServerError)
			f.enqueue(t, webhook.Event{Type: "b"})
			f.drain(t, 1)
			waiting := f.enqueue(t, webhook.Event{Type: "c"})

			s.set(tc.to, nil, false)
			f.clock.Advance(time.Hour) // the retry is due too
			f.drain(t, 2)
			if got := r.requests.Load(); got != 2 {
				t.Fatalf("receiver got %d requests, want 2", got)
			}
			for _, d := range f.deliveries(t) {
				if d.State != webhook.StateSucceeded && (d.State != webhook.StatePending || d.LastError != tc.class) {
					t.Errorf("delivery of %s = %+v (waiting %s)", d.EventType, d, waiting)
				}
			}

			// Loosened again, the next attempt gets through.
			s.set(local(), nil, false)
			r.status.Store(http.StatusOK)
			f.clock.Advance(12 * time.Hour)
			f.drain(t, 2)
			if got := r.requests.Load(); got != 4 {
				t.Fatalf("receiver got %d requests, want 4", got)
			}
		})
	}
}

func TestNetworkPolicyKeepsNoConnection(t *testing.T) {
	t.Parallel()
	for _, useTLS := range []bool{false, true} {
		name := map[bool]string{false: "http1", true: "http2"}[useTLS]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, s := newPolicyFixture(t)
			r, cert := newCounting(t, useTLS)
			if cert != nil {
				p := local()
				p.ExtraRoots = []*x509.Certificate{cert}
				s.set(p, nil, false)
			}
			f.endpoint(t, r.url)
			for range 2 {
				f.enqueue(t, webhook.Event{Type: "a"})
				f.drain(t, 1)
			}
			if r.requests.Load() != 2 || r.opened.Load() != 2 {
				t.Fatalf("%d requests on %d connections, want 2 on 2: %+v", r.requests.Load(), r.opened.Load(), f.deliveries(t))
			}
			if useTLS && r.proto.Load() != 2 {
				t.Errorf("HTTP/%d, want 2", r.proto.Load())
			}
			// The server notices the close a moment later.
			deadline := time.After(10 * time.Second)
			for r.finished.Load() != 2 {
				select {
				case <-deadline:
					t.Fatalf("%d of 2 connections closed", r.finished.Load())
				case <-time.After(time.Millisecond):
				}
			}
		})
	}
}

func TestNetworkPolicyFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		err    error
		panics bool
	}{
		{"error", errors.New("settings-error-text"), false},
		{"panic", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, s := newPolicyFixture(t)
			r, _ := newCounting(t, false)
			f.endpoint(t, r.url)
			f.enqueue(t, webhook.Event{Type: "a"})
			f.setPace(t, "prompt")

			s.set(local(), tc.err, tc.panics)
			f.drain(t, 1)
			d := f.delivery(t)
			if d.State != webhook.StatePending || d.Attempts != 1 || d.LastError != "network policy unavailable" || r.opened.Load() != 0 {
				t.Fatalf("delivery = %+v, %d connections", d, r.opened.Load())
			}
			a, err := f.hooks.Attempts(t.Context(), f.db.Read(), d.ID)
			if err != nil || len(a) != 1 || a[0].Error != "network policy unavailable" {
				t.Fatalf("attempts = %+v, %v", a, err)
			}
			if got := f.pace(t); got != "prompt" {
				t.Errorf("pace = %q, want it kept", got)
			}
			if !strings.Contains(f.logs.String(), "cannot get the network policy") {
				t.Errorf("logs = %s", f.logs)
			}

			s.set(local(), nil, false)
			f.clock.Advance(time.Hour)
			f.drain(t, 1)
			if d := f.delivery(t); d.State != webhook.StateSucceeded || d.Attempts != 2 {
				t.Fatalf("delivery = %+v", d)
			}
		})
	}
}

// A function that does not return fails the attempt at the send timeout.
func TestNetworkPolicyTimeout(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var hang atomic.Bool
	f := newFixture(t)
	f.hooks = f.open(t, local(), webhook.WithTimeout(50*time.Millisecond),
		webhook.WithNetworkPolicy(func(context.Context) (netpolicy.Policy, error) {
			if hang.Load() {
				<-release // ignores its context
			}
			return local(), nil
		}))
	r, _ := newCounting(t, false)
	f.endpoint(t, r.url)
	f.enqueue(t, webhook.Event{Type: "a"})
	hang.Store(true)
	f.drain(t, 1)
	if d := f.delivery(t); d.LastError != "network policy unavailable" || r.opened.Load() != 0 {
		t.Fatalf("delivery = %+v", d)
	}
}

func TestNetworkPolicyOnSave(t *testing.T) {
	t.Parallel()
	f, s := newPolicyFixture(t)
	ctx := t.Context()
	in := webhook.EndpointInput{URL: "http://127.0.0.1:9/a", Events: []string{"*"}}
	e, _, err := f.hooks.CreateEndpoint(ctx, f.db.Write(), in)
	if err != nil {
		t.Fatal(err)
	}
	other := "http://127.0.0.1:9/b"
	update := func(u webhook.EndpointUpdate) error {
		_, err := f.hooks.UpdateEndpoint(ctx, f.db.Write(), e.ID, u, e.Version)
		return err
	}
	create := func() error {
		_, _, err := f.hooks.CreateEndpoint(ctx, f.db.Write(), in)
		return err
	}

	s.set(netpolicy.Policy{}, nil, false)
	for _, err := range []error{create(), update(webhook.EndpointUpdate{URL: &other})} {
		if !errors.Is(err, webhook.ErrInvalidEndpoint) {
			t.Errorf("refused url: %v", err)
		}
	}

	boom := errors.New("boom")
	for _, tc := range []struct {
		err    error
		panics bool
	}{{boom, false}, {nil, true}} {
		s.set(local(), tc.err, tc.panics)
		for _, err := range []error{create(), update(webhook.EndpointUpdate{URL: &other})} {
			if !errors.Is(err, webhook.ErrPolicy) || errors.Is(err, webhook.ErrInvalidEndpoint) ||
				apperr.CodeOf(err) != apperr.CodeUnavailable || (tc.err != nil && !errors.Is(err, boom)) {
				t.Errorf("failing function: %v", err)
			}
		}
	}
	all, err := f.hooks.Endpoints(ctx, f.db.Read())
	if err != nil || len(all) != 1 || all[0].URL != in.URL || all[0].Version != 1 {
		t.Fatalf("endpoints = %+v, %v", all, err)
	}
	// Without a URL the function is not asked.
	off := true
	if err := update(webhook.EndpointUpdate{Disabled: &off}); err != nil {
		t.Fatal(err)
	}
}

// Without the option, and with a nil function, the policy of New applies.
func TestNetworkPolicyNil(t *testing.T) {
	t.Parallel()
	f := newFixture(t, webhook.WithNetworkPolicy(nil))
	r, _ := newCounting(t, false)
	f.endpoint(t, r.url)
	for range 2 {
		f.enqueue(t, webhook.Event{Type: "a"})
		f.drain(t, 1)
	}
	if r.requests.Load() != 2 || r.opened.Load() != 1 {
		t.Fatalf("%d requests on %d connections, want 2 on 1", r.requests.Load(), r.opened.Load())
	}
}

func TestPurgeTx(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	before := start.Add(time.Hour)
	ctx := t.Context()

	if _, _, err := f.hooks.PurgeTx(ctx, nil, before); !errors.Is(err, webhook.ErrInvalidOption) {
		t.Fatalf("nil querier: %v", err)
	}
	purge := func(end error) (n int64, more bool) {
		err := f.db.Tx(ctx, "purge", func(tx *sqlitedb.Tx) error {
			var err error
			n, more, err = f.hooks.PurgeTx(ctx, tx, before)
			if err != nil {
				return err
			}
			return end
		})
		if !errors.Is(err, end) {
			t.Fatal(err)
		}
		return n, more
	}
	purge(errors.New("roll back"))
	if len(f.deliveries(t)) != 1 {
		t.Fatal("purged although rolled back")
	}
	if n, more := purge(nil); n != 1 || more || len(f.deliveries(t)) != 0 {
		t.Fatalf("PurgeTx = %d, %v", n, more)
	}
	canceled, cancel := context.WithCancel(ctx)
	err := f.db.Tx(ctx, "purge", func(tx *sqlitedb.Tx) error {
		cancel()
		_, _, err := f.hooks.PurgeTx(canceled, tx, before)
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}
