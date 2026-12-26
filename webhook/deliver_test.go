package webhook_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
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
		"Content-Type": "application/json", "X-Webhook-Event-Id": id, "X-Webhook-Event-Type": "user.created",
		"X-Webhook-Delivery-Id": d.ID, "X-Webhook-Attempt": "1",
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
	if got.header.Get("X-Acme-Event-Id") != "my-id" || got.header.Get("Acme-Signature") == "" {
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
		{"data and body", webhook.Event{Type: "user.x", Data: 1, Body: []byte("{}")}, webhook.ErrInvalidEvent},
		{"bad body", webhook.Event{Type: "user.x", Body: []byte("{")}, webhook.ErrInvalidEvent},
		{"empty body", webhook.Event{Type: "user.x", Body: []byte{}}, webhook.ErrInvalidEvent},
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
	signature := func(got request) string { return got.header.Get("X-Webhook-Signature") }
	during := send()
	// The old secret signs last, for receivers that read only the last v1.
	if want := webhook.Sign(start, during.body, []byte(next), []byte(old)); signature(during) != want {
		t.Fatalf("signature = %s, want %s", signature(during), want)
	}
	if err := errors.Join(verify(old, during), verify(next, during)); err != nil {
		t.Fatal("during overlap:", err)
	}
	f.clock.Advance(2 * time.Hour)
	after := send()
	if want := webhook.Sign(f.clock.Now(), after.body, []byte(next)); signature(after) != want {
		t.Fatalf("signature after the overlap = %s, want %s", signature(after), want)
	}
	if err := verify(old, after); !errors.Is(err, webhook.ErrSignature) {
		t.Fatalf("old secret after overlap: %v", err)
	}

	last, err := f.hooks.RotateSecret(t.Context(), f.db.Write(), e.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	replaced := send()
	if want := webhook.Sign(f.clock.Now(), replaced.body, []byte(last.Reveal())); signature(replaced) != want {
		t.Fatalf("signature without overlap = %s, want %s", signature(replaced), want)
	}
	list, err := f.hooks.Endpoints(t.Context(), f.db.Read())
	if err != nil || list[0].Version != 3 || !list[0].PreviousSecretExpiresAt.IsZero() {
		t.Fatalf("endpoints = %+v, %v", list, err)
	}
	if _, err := f.hooks.RotateSecret(t.Context(), f.db.Write(), "whe_unknown", 0); !errors.Is(err, webhook.ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
}

// A previous secret that cannot be opened does not stop deliveries.
func TestUnreadablePreviousSecret(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	e, _ := f.endpoint(t, r.URL)
	next, err := f.hooks.RotateSecret(t.Context(), f.db.Write(), e.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Write().ExecContext(t.Context(), "UPDATE webhook_endpoints SET previous_secret = x'00'"); err != nil {
		t.Fatal(err)
	}
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	if d := f.delivery(t); d.State != webhook.StateSucceeded {
		t.Fatalf("delivery = %+v", d)
	}
	got := <-r.got
	if want := webhook.Sign(start, got.body, []byte(next.Reveal())); got.header.Get("X-Webhook-Signature") != want {
		t.Errorf("signature = %s, want %s", got.header.Get("X-Webhook-Signature"), want)
	}
	if !strings.Contains(f.logs.String(), "previous secret cannot be opened") {
		t.Errorf("logs = %s", f.logs)
	}
}

func TestRawBody(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	_, secret := f.endpoint(t, r.URL)
	// Spaces, key order, escapes and number forms all stay.
	raw := "\n{ \"specversion\":\"1.0\", \"id\":\"evt-1\",\"type\":\"user.created\", \"data\":{\"b\":1.00,\"a\":\"<&>\"} }\n"
	f.enqueue(t, webhook.Event{ID: "evt-1", Type: "user.created", Body: []byte(raw)})
	f.drain(t, 1)
	got := <-r.got
	if string(got.body) != raw || got.header.Get("X-Webhook-Event-Id") != "evt-1" {
		t.Errorf("body = %q, headers %v", got.body, got.header)
	}
	if err := webhook.Verify([]byte(secret), got.header.Get("X-Webhook-Signature"), []byte(raw), start, 0); err != nil {
		t.Error(err)
	}
}

func TestBodySizeLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	f.endpoint(t, r.URL)
	send := func(e webhook.Event) error {
		return f.db.Tx(t.Context(), "enqueue", func(tx *sqlitedb.Tx) error {
			_, err := f.hooks.Enqueue(t.Context(), tx, e)
			return err
		})
	}
	text := func(n int) string { return strings.Repeat("a", n) }
	const id = "x"
	envelope := len(`{"id":"x","type":"a","created_at":"2026-01-02T03:04:05.000Z","data":""}`)
	for name, e := range map[string]webhook.Event{
		"body": {Type: "a", Body: []byte(`"` + text(webhook.MaxBodySize-1) + `"`)},
		"data": {ID: id, Type: "a", Data: text(webhook.MaxBodySize - envelope + 1)},
	} {
		if err := send(e); !errors.Is(err, webhook.ErrInvalidEvent) {
			t.Errorf("%s over the limit: %v", name, err)
		}
	}
	for name, e := range map[string]webhook.Event{
		"body": {Type: "a", Body: []byte(`"` + text(webhook.MaxBodySize-2) + `"`)},
		"data": {ID: id, Type: "a", Data: text(webhook.MaxBodySize - envelope)},
	} {
		if err := send(e); err != nil {
			t.Errorf("%s at the limit: %v", name, err)
		}
	}
}

// Every send of a delivery has the same delivery ID.
func TestDeliveryIDStays(t *testing.T) {
	t.Parallel()
	f := newFixture(t, webhook.WithBackoff(backoff.Policy{Base: time.Minute}))
	r := newReceiver(t)
	r.status.Store(http.StatusInternalServerError)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	f.clock.Advance(time.Minute)
	f.drain(t, 1)
	first, second := (<-r.got).header, (<-r.got).header
	if id := first.Get("X-Webhook-Delivery-Id"); id == "" || id != second.Get("X-Webhook-Delivery-Id") {
		t.Errorf("delivery ids %q and %q", id, second.Get("X-Webhook-Delivery-Id"))
	}
	if first.Get("X-Webhook-Attempt") != "1" || second.Get("X-Webhook-Attempt") != "2" {
		t.Error("attempts are not counted")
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

// More than one batch: every batch takes its own events along.
func TestPurgeInBatches(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t, sqlitetest.Exempt("webhook.purge"))
	if err := webhook.Install(t.Context(), db.Write()); err != nil {
		t.Fatal(err)
	}
	f := &fixture{db: db, clock: clock.NewFake(start), logs: &logBuffer{}}
	f.hooks = f.open(t, local())
	e, _ := f.endpoint(t, "http://127.0.0.1:1")
	const n = 1200
	const series = "WITH RECURSIVE s(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM s WHERE n < ?) "
	for _, q := range []string{
		series + "INSERT INTO webhook_events SELECT 'v' || n, 'a', x'00', 1 FROM s",
		series + "INSERT INTO webhook_deliveries (id, event_id, endpoint_id, state, attempts, next_at, created_at, finished_at) " +
			"SELECT 'd' || n, 'v' || n, (SELECT id FROM webhook_endpoints), 'succeeded', 1, 1, 1, n FROM s",
	} {
		if _, err := db.Write().ExecContext(t.Context(), q, n); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.hooks.Purge(t.Context(), time.UnixMilli(n)) // all but the last
	if err != nil || got != n-1 {
		t.Fatal(got, err)
	}
	var events int
	if err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM webhook_events").Scan(&events); err != nil || events != 1 {
		t.Fatalf("%d events left, %v", events, err)
	}
	if d := f.delivery(t); d.EndpointID != e.ID || d.ID != "d1200" {
		t.Errorf("left %+v", d)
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
