package webhook_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/webhook"
)

func TestDeliver(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	e, secret := f.endpoint(t, r.URL, "user.*")
	id := f.enqueue(t, webhook.Event{Type: "user.created", Data: map[string]int{"n": 1}})
	f.drain(t, 1)

	got := <-r.got
	d := f.delivery(t)
	for name, want := range map[string]string{
		"Content-Type": "application/json", "X-Webhook-Id": id, "X-Webhook-Event": "user.created",
		"X-Webhook-Delivery": d.ID, "X-Webhook-Attempt": "1",
	} {
		if got.header.Get(name) != want {
			t.Errorf("%s = %q, want %q", name, got.header.Get(name), want)
		}
	}
	if want := `{"id":"` + id + `","type":"user.created","created_at":"2026-01-02T03:04:05.000Z","data":{"n":1}}`; string(got.body) != want {
		t.Errorf("body = %s", got.body)
	}
	if err := webhook.Verify([]byte(secret), got.header.Get("X-Webhook-Signature"), got.body, start, 0); err != nil {
		t.Error(err)
	}
	if d.State != webhook.StateSucceeded || d.Attempts != 1 || d.LastStatus != 200 || d.EventID != id ||
		d.EndpointID != e.ID || d.EventType != "user.created" || d.FinishedAt.IsZero() {
		t.Errorf("delivery = %+v", d)
	}
	a, err := f.hooks.Attempts(t.Context(), f.db.Read(), d.ID)
	if err != nil || len(a) != 1 || a[0].Status != 200 || a[0].Error != "" || a[0].DeliveryID != d.ID {
		t.Errorf("attempts = %+v, %v", a, err)
	}
}

func TestHeaderOptions(t *testing.T) {
	t.Parallel()
	f := newFixture(t, webhook.WithHeaderPrefix("X-Acme-"), webhook.WithSignatureHeader("Acme-Signature"))
	r := newReceiver(t)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{ID: "my-id", Type: "a"})
	f.drain(t, 1)
	got := <-r.got
	if got.header.Get("X-Acme-Id") != "my-id" || got.header.Get("Acme-Signature") == "" {
		t.Errorf("headers = %v", got.header)
	}
	var body struct{ Data any }
	if err := json.Unmarshal(got.body, &body); err != nil || body.Data != nil {
		t.Errorf("body = %s, %v", got.body, err)
	}
}

func TestStatuses(t *testing.T) {
	t.Parallel()
	const pause = time.Minute
	tests := []struct {
		name       string
		status     int
		retryAfter string
		state      webhook.State
		wait       time.Duration
	}{
		{"no content", 204, "", webhook.StateSucceeded, 0},
		{"gone", 410, "", webhook.StateFailed, 0},
		{"redirect", 302, "", webhook.StatePending, pause},
		{"client error", 404, "", webhook.StatePending, pause},
		{"server error", 500, "", webhook.StatePending, pause},
		{"retry after", 429, "600", webhook.StatePending, 10 * time.Minute},
		{"short retry after", 503, "1", webhook.StatePending, pause},
		{"long retry after", 503, "86400", webhook.StatePending, time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, webhook.WithBackoff(backoff.Policy{Base: pause, Max: time.Hour}))
			r := newReceiver(t)
			r.status.Store(int64(tt.status))
			if tt.retryAfter != "" {
				r.retryAfter.Store(tt.retryAfter)
			}
			f.endpoint(t, r.URL)
			f.enqueue(t, webhook.Event{Type: "a"})
			f.drain(t, 1)
			d := f.delivery(t)
			if d.State != tt.state || d.LastStatus != tt.status {
				t.Fatalf("delivery = %+v", d)
			}
			if tt.wait != 0 && d.NextAt.Sub(start) != tt.wait {
				t.Errorf("waits %v, want %v", d.NextAt.Sub(start), tt.wait)
			}
		})
	}
}

func TestAttemptsRunOutAndRetry(t *testing.T) {
	t.Parallel()
	f := newFixture(t, webhook.WithMaxAttempts(2), webhook.WithBackoff(backoff.Policy{Base: time.Minute}))
	r := newReceiver(t)
	r.status.Store(http.StatusInternalServerError)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	f.drain(t, 0) // not due yet
	f.clock.Advance(time.Minute)
	f.drain(t, 1)
	d := f.delivery(t)
	if d.State != webhook.StateFailed || d.Attempts != 2 || d.LastError != "status 500" {
		t.Fatalf("delivery = %+v", d)
	}

	r.status.Store(http.StatusOK)
	retry := func(id string) error {
		return f.db.Tx(t.Context(), "retry", func(tx *sqlitedb.Tx) error { return f.hooks.Retry(t.Context(), tx, id) })
	}
	if err := retry(d.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.delivery(t); got.State != webhook.StatePending || got.Attempts != 0 || !got.FinishedAt.IsZero() {
		t.Fatalf("after retry = %+v", got)
	}
	f.drain(t, 1)
	if got := f.delivery(t); got.State != webhook.StateSucceeded || got.Attempts != 1 {
		t.Fatalf("delivery = %+v", got)
	}
	if a, err := f.hooks.Attempts(t.Context(), f.db.Read(), d.ID); err != nil || len(a) != 3 {
		t.Fatalf("attempts = %d, %v", len(a), err)
	}
	if err := retry("whd_unknown"); !errors.Is(err, webhook.ErrNotFound) {
		t.Errorf("Retry unknown = %v", err)
	}
}

func TestRetryPendingAndSending(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	r.status.Store(http.StatusInternalServerError)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	id := f.delivery(t).ID
	retry := func() {
		t.Helper()
		err := f.db.Tx(t.Context(), "retry", func(tx *sqlitedb.Tx) error { return f.hooks.Retry(t.Context(), tx, id) })
		if err != nil {
			t.Fatal(err)
		}
	}
	retry()
	if d := f.delivery(t); d.Attempts != 1 || !d.NextAt.Equal(start) {
		t.Fatalf("pending = %+v", d)
	}
	if _, ok, err := f.hooks.ClaimOne(t.Context()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	retry()
	if d := f.delivery(t); d.State != webhook.StateSending {
		t.Fatalf("sending = %+v", d)
	}
}

func TestEnqueue(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	f.endpoint(t, r.URL, "user.*")
	if _, _, err := f.hooks.CreateEndpoint(t.Context(), f.db.Write(),
		webhook.EndpointInput{URL: r.URL, Events: []string{"*"}, Disabled: true}); err != nil {
		t.Fatal(err)
	}

	errStop := errors.New("stop")
	err := f.db.Tx(t.Context(), "rollback", func(tx *sqlitedb.Tx) error {
		if _, err := f.hooks.Enqueue(t.Context(), tx, webhook.Event{Type: "user.created"}); err != nil {
			return err
		}
		return errStop
	})
	if !errors.Is(err, errStop) {
		t.Fatal(err)
	}
	f.drain(t, 0)

	if id := f.enqueue(t, webhook.Event{Type: "order.paid"}); id == "" {
		t.Error("no id for an unmatched event")
	}
	var events int
	if err := f.db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM webhook_events").Scan(&events); err != nil || events != 0 {
		t.Fatalf("events = %d, %v", events, err)
	}

	f.enqueue(t, webhook.Event{ID: "one", Type: "user.created"})
	tests := []struct {
		name  string
		event webhook.Event
		want  error
	}{
		{"duplicate", webhook.Event{ID: "one", Type: "user.created"}, webhook.ErrDuplicate},
		{"no type", webhook.Event{}, webhook.ErrInvalidEvent},
		{"bad id", webhook.Event{ID: "a b", Type: "user.x"}, webhook.ErrInvalidEvent},
		{"bad data", webhook.Event{Type: "user.x", Data: func() {}}, webhook.ErrInvalidEvent},
	}
	for _, tt := range tests {
		err := f.db.Tx(t.Context(), "enqueue", func(tx *sqlitedb.Tx) error {
			_, err := f.hooks.Enqueue(t.Context(), tx, tt.event)
			return err
		})
		if !errors.Is(err, tt.want) {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
	if _, err := f.hooks.Enqueue(t.Context(), nil, webhook.Event{Type: "a"}); !errors.Is(err, webhook.ErrInvalidOption) {
		t.Errorf("nil querier: %v", err)
	}
	if err := f.hooks.Retry(t.Context(), nil, "x"); !errors.Is(err, webhook.ErrInvalidOption) {
		t.Errorf("nil querier: %v", err)
	}
	if n := len(f.deliveries(t)); n != 1 {
		t.Errorf("%d deliveries", n)
	}
}

func TestExpiredLeaseAndStaleSender(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	stale, ok, err := f.hooks.ClaimOne(t.Context())
	if !ok || err != nil {
		t.Fatal(ok, err)
	}

	// A restarted process takes over once the lease has expired.
	restarted := f.open(t, local())
	if n, err := restarted.Drain(t.Context()); n != 0 || err != nil {
		t.Fatal("claimed a leased delivery", n, err)
	}
	f.clock.Advance(time.Minute)
	if n, err := restarted.Drain(t.Context()); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	<-r.got

	r.status.Store(http.StatusGone)
	stale()
	d := f.delivery(t)
	if d.State != webhook.StateSucceeded || d.LastStatus != 200 || d.Attempts != 2 {
		t.Fatalf("stale sender overwrote: %+v", d)
	}
	if a, err := f.hooks.Attempts(t.Context(), f.db.Read(), d.ID); err != nil || len(a) != 1 {
		t.Fatalf("attempts = %+v, %v", a, err)
	}
}

func TestExpiredLeaseOfLastAttempt(t *testing.T) {
	t.Parallel()
	f := newFixture(t, webhook.WithMaxAttempts(1))
	r := newReceiver(t)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	if _, ok, err := f.hooks.ClaimOne(t.Context()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	f.clock.Advance(time.Minute)
	f.drain(t, 0)
	if d := f.delivery(t); d.State != webhook.StateFailed || d.LastError != "lease expired" {
		t.Fatalf("delivery = %+v", d)
	}
}

func TestRotation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	e, old := f.endpoint(t, r.URL)
	s, err := f.hooks.RotateSecret(t.Context(), f.db.Write(), e.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	next := s.Reveal()
	send := func() request {
		t.Helper()
		f.enqueue(t, webhook.Event{Type: "a"})
		f.drain(t, 1)
		return <-r.got
	}
	verify := func(secret string, got request) error {
		return webhook.Verify([]byte(secret), got.header.Get("X-Webhook-Signature"), got.body, f.clock.Now(), 0)
	}
	during := send()
	if err := errors.Join(verify(old, during), verify(next, during)); err != nil {
		t.Fatal("during overlap:", err)
	}
	f.clock.Advance(2 * time.Hour)
	after := send()
	if err := verify(next, after); err != nil {
		t.Fatal(err)
	}
	if err := verify(old, after); !errors.Is(err, webhook.ErrSignature) {
		t.Fatalf("old secret after overlap: %v", err)
	}

	if _, err := f.hooks.RotateSecret(t.Context(), f.db.Write(), e.ID, 0); err != nil {
		t.Fatal(err)
	}
	if err := verify(next, send()); !errors.Is(err, webhook.ErrSignature) {
		t.Fatalf("old secret without overlap: %v", err)
	}
	list, err := f.hooks.Endpoints(t.Context(), f.db.Read())
	if err != nil || list[0].Version != 3 || !list[0].PreviousSecretExpiresAt.IsZero() {
		t.Fatalf("endpoints = %+v, %v", list, err)
	}
	if _, err := f.hooks.RotateSecret(t.Context(), f.db.Write(), "whe_unknown", 0); !errors.Is(err, webhook.ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
}

func TestPurge(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	f.clock.Advance(time.Hour)
	f.enqueue(t, webhook.Event{Type: "b"}) // pending, older than the cutoff below

	if n, err := f.hooks.Purge(t.Context(), start); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := f.hooks.Purge(t.Context(), start.Add(48*time.Hour)); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if d := f.delivery(t); d.EventType != "b" {
		t.Fatalf("left %+v", d)
	}
	var events, attempts int
	err := f.db.Read().QueryRowContext(t.Context(),
		"SELECT (SELECT count(*) FROM webhook_events), (SELECT count(*) FROM webhook_attempts)").Scan(&events, &attempts)
	if err != nil || events != 1 || attempts != 0 {
		t.Fatal(events, attempts, err)
	}
}

func TestDeliveryFilter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	e, _ := f.endpoint(t, r.URL)
	first := f.enqueue(t, webhook.Event{Type: "a"})
	f.enqueue(t, webhook.Event{Type: "b"})
	all := f.deliveries(t)
	if len(all) != 2 || all[0].EventType != "b" {
		t.Fatalf("all = %+v", all)
	}
	for _, filter := range []webhook.DeliveryFilter{
		{EventID: first},
		{Before: all[0].ID},
		{EndpointID: e.ID, State: webhook.StatePending, Before: all[0].ID, Limit: 5000},
	} {
		got, err := f.hooks.Deliveries(t.Context(), f.db.Read(), filter)
		if err != nil || len(got) != 1 || got[0].EventID != first {
			t.Errorf("%+v: %+v, %v", filter, got, err)
		}
	}
}
