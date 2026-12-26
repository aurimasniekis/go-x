package webhook_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/webhook"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(status int) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}
}

func (f *fixture) limited(t *testing.T, in webhook.EndpointInput) webhook.Endpoint {
	t.Helper()
	in.URL, in.Events = "http://127.0.0.1:9", []string{"*"}
	e, _, err := f.hooks.CreateEndpoint(t.Context(), f.db.Write(), in)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (f *fixture) update(t *testing.T, e webhook.Endpoint, in webhook.EndpointUpdate) webhook.Endpoint {
	t.Helper()
	e, err := f.hooks.UpdateEndpoint(t.Context(), f.db.Write(), e.ID, in, e.Version)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (f *fixture) byEndpoint(t *testing.T) map[string]webhook.Delivery {
	t.Helper()
	out := map[string]webhook.Delivery{}
	d := f.deliveries(t)
	for i := range d {
		out[d[i].EndpointID] = d[i]
	}
	return out
}

// runOut sends and advances past every pause until nothing is due.
func (f *fixture) runOut(t *testing.T) {
	t.Helper()
	for {
		n, err := f.hooks.Drain(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
		f.clock.Advance(24 * time.Hour)
	}
}

func refuse(*http.Request) (*http.Response, error) {
	return answer(http.StatusInternalServerError), nil
}

func TestEndpointMaxAttempts(t *testing.T) {
	t.Parallel()
	f := newFixture(t, webhook.WithMaxAttempts(4))
	f.hooks.UseTransport(roundTrip(refuse))
	two := f.limited(t, webhook.EndpointInput{MaxAttempts: 2})
	six := f.limited(t, webhook.EndpointInput{MaxAttempts: 6})
	module := f.limited(t, webhook.EndpointInput{})
	f.enqueue(t, webhook.Event{Type: "order.paid"})
	f.runOut(t)
	got := f.byEndpoint(t)
	for id, want := range map[string]int{two.ID: 2, six.ID: 6, module.ID: 4} {
		if d := got[id]; d.State != webhook.StateFailed || d.Attempts != want {
			t.Errorf("%s after %d attempts, want failed after %d", d.State, d.Attempts, want)
		}
	}
}

// A changed number applies to a delivery that waits, from its next attempt.
func TestEndpointMaxAttemptsChanged(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		limit int
		want  int
	}{
		{"raised", 5, 5},
		{"lowered to the attempts made", 3, 4},
		{"lowered below them", 1, 4},
		{"cleared", 0, 8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, webhook.WithMaxAttempts(8))
			f.hooks.UseTransport(roundTrip(refuse))
			e := f.limited(t, webhook.EndpointInput{MaxAttempts: 6})
			f.enqueue(t, webhook.Event{Type: "order.paid"})
			for range 3 {
				f.drain(t, 1)
				f.clock.Advance(24 * time.Hour)
			}
			f.update(t, e, webhook.EndpointUpdate{MaxAttempts: &tt.limit})
			f.runOut(t)
			if d := f.delivery(t); d.State != webhook.StateFailed || d.Attempts != tt.want {
				t.Errorf("%s after %d attempts, want failed after %d", d.State, d.Attempts, tt.want)
			}
		})
	}
}

func TestEndpointTimeout(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// The receiver needs 30 seconds: it gets them only from a deadline that
	// allows that.
	f.hooks.UseTransport(roundTrip(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) < 30*time.Second {
			return nil, context.DeadlineExceeded
		}
		return answer(http.StatusOK), nil
	}))
	short := f.limited(t, webhook.EndpointInput{Timeout: time.Second})
	long := f.limited(t, webhook.EndpointInput{Timeout: time.Minute})
	module := f.limited(t, webhook.EndpointInput{})
	f.enqueue(t, webhook.Event{Type: "order.paid"})
	f.drain(t, 3)
	got := f.byEndpoint(t)
	if d := got[short.ID]; d.State != webhook.StatePending || d.LastError != "timeout" {
		t.Errorf("short: %+v", d)
	}
	if d := got[long.ID]; d.State != webhook.StateSucceeded {
		t.Errorf("long: %+v", d)
	}
	if d := got[module.ID]; d.LastError != "timeout" {
		t.Errorf("module's 10s: %+v", d)
	}
	// A change applies to the delivery that waits.
	minute := time.Minute
	f.update(t, short, webhook.EndpointUpdate{Timeout: &minute})
	f.clock.Advance(time.Hour)
	f.drain(t, 2)
	if d := f.byEndpoint(t)[short.ID]; d.State != webhook.StateSucceeded {
		t.Errorf("short, then long: %+v", d)
	}
}

// The client made by New must not cut a send off before the longest timeout.
func TestClientAllowsTheLongestTimeout(t *testing.T) {
	t.Parallel()
	f := newFixture(t, webhook.WithTimeout(time.Second))
	c := f.hooks.Client()
	transport, ok := c.Transport.(*http.Transport)
	if !ok || c.Timeout < webhook.MaxEndpointTimeout || transport.ResponseHeaderTimeout < webhook.MaxEndpointTimeout {
		t.Errorf("client timeout %v", c.Timeout)
	}
}

// A send with a long timeout is not taken for dead, or for one written with a
// wrong clock, while it can still be running.
func TestEndpointTimeoutLease(t *testing.T) {
	t.Parallel()
	// A short longest pause makes "too far ahead" as near as it gets.
	f := newFixture(t, webhook.WithBackoff(backoff.Policy{Base: time.Second, Max: time.Second}))
	f.hooks.UseTransport(roundTrip(refuse))
	f.limited(t, webhook.EndpointInput{Timeout: webhook.MaxEndpointTimeout, MaxAttempts: 1})
	f.enqueue(t, webhook.Event{Type: "order.paid"})
	_, ok, err := f.hooks.ClaimOne(t.Context())
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	for _, after := range []time.Duration{0, time.Minute, webhook.MaxEndpointTimeout - time.Minute} {
		f.clock.Advance(after)
		f.drain(t, 0)
		if d := f.delivery(t); d.State != webhook.StateSending {
			t.Fatalf("%+v", d)
		}
	}
	// The sender died: with one attempt allowed, the delivery fails.
	f.clock.Advance(time.Hour)
	f.drain(t, 0)
	if d := f.delivery(t); d.State != webhook.StateFailed || d.LastError != "lease expired" {
		t.Errorf("%+v", d)
	}
}

func TestEndpointLimitsStored(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	e := f.limited(t, webhook.EndpointInput{Timeout: 90*time.Second + time.Microsecond, MaxAttempts: 20})
	check := func(timeout time.Duration, attempts int) {
		t.Helper()
		list, err := f.hooks.Endpoints(t.Context(), f.db.Read())
		if err != nil {
			t.Fatal(err)
		}
		for _, got := range []webhook.Endpoint{e, list[0]} {
			if got.Timeout != timeout || got.MaxAttempts != attempts {
				t.Errorf("limits %v, %d; want %v, %d", got.Timeout, got.MaxAttempts, timeout, attempts)
			}
		}
	}
	check(90*time.Second, 20)
	e = f.update(t, e, webhook.EndpointUpdate{})
	check(90*time.Second, 20)
	second, one, none, zero := time.Second, 1, time.Duration(0), 0
	e = f.update(t, e, webhook.EndpointUpdate{Timeout: &second, MaxAttempts: &one})
	check(time.Second, 1)
	e = f.update(t, e, webhook.EndpointUpdate{Timeout: &none, MaxAttempts: &zero})
	check(0, 0)

	tests := []struct {
		name     string
		timeout  time.Duration
		attempts int
	}{
		{"short timeout", time.Second - 1, 0},
		{"long timeout", webhook.MaxEndpointTimeout + 1, 0},
		{"negative timeout", -time.Second, 0},
		{"too many attempts", 0, webhook.MaxEndpointAttempts + 1},
		{"negative attempts", 0, -1},
	}
	for _, tt := range tests {
		_, _, err := f.hooks.CreateEndpoint(t.Context(), f.db.Write(), webhook.EndpointInput{
			URL: "http://127.0.0.1:9", Events: []string{"*"}, Timeout: tt.timeout, MaxAttempts: tt.attempts,
		})
		if !errors.Is(err, webhook.ErrInvalidEndpoint) {
			t.Errorf("create, %s: %v", tt.name, err)
		}
		_, err = f.hooks.UpdateEndpoint(t.Context(), f.db.Write(), e.ID,
			webhook.EndpointUpdate{Timeout: &tt.timeout, MaxAttempts: &tt.attempts}, e.Version)
		if !errors.Is(err, webhook.ErrInvalidEndpoint) {
			t.Errorf("update, %s: %v", tt.name, err)
		}
	}
}
