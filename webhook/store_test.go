package webhook_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/redact"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
	"github.com/aurimasniekis/go-x/webhook"
)

func TestEndpoints(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	e, _ := f.endpoint(t, "http://127.0.0.1:1/hook", "user.*")
	ptr := func(s string) *string { return &s }
	update := func(id string, in webhook.EndpointUpdate, version int64) (webhook.Endpoint, error) {
		return f.hooks.UpdateEndpoint(t.Context(), f.db.Write(), id, in, version)
	}

	got, err := update(e.ID, webhook.EndpointUpdate{URL: ptr("http://127.0.0.1:1/new"), Description: ptr("d"), Events: []string{"*"}}, 1)
	if err != nil || got.Version != 2 {
		t.Fatal(got, err)
	}
	list, err := f.hooks.Endpoints(t.Context(), f.db.Read())
	if err != nil || len(list) != 1 || list[0].URL != got.URL || list[0].Description != "d" ||
		!slices.Equal(list[0].Events, []string{"*"}) || !list[0].CreatedAt.Equal(start) {
		t.Fatalf("list = %+v, %v", list, err)
	}

	tests := []struct {
		name    string
		id      string
		in      webhook.EndpointUpdate
		version int64
		want    error
		code    apperr.Code
	}{
		{"no version", e.ID, webhook.EndpointUpdate{}, 0, webhook.ErrVersion, apperr.CodePreconditionRequired},
		{"stale", e.ID, webhook.EndpointUpdate{}, 1, webhook.ErrVersion, apperr.CodePrecondition},
		{"unknown", "whe_x", webhook.EndpointUpdate{}, 1, webhook.ErrNotFound, apperr.CodeNotFound},
		{"bad events", e.ID, webhook.EndpointUpdate{Events: []string{}}, 2, webhook.ErrInvalidEndpoint, apperr.CodeInvalid},
	}
	for _, tt := range tests {
		_, err := update(tt.id, tt.in, tt.version)
		if !errors.Is(err, tt.want) || apperr.CodeOf(err) != tt.code {
			t.Errorf("%s: %v (%s)", tt.name, err, apperr.CodeOf(err))
		}
	}

	// An endpoint the policy no longer allows can still be disabled.
	strict := f.open(t, netpolicy.Policy{})
	disabled := true
	off, err := strict.UpdateEndpoint(t.Context(), f.db.Write(), e.ID, webhook.EndpointUpdate{Disabled: &disabled}, 2)
	if err != nil || off.DisabledAt.IsZero() {
		t.Fatal(off, err)
	}
	if _, err := strict.UpdateEndpoint(t.Context(), f.db.Write(), e.ID, webhook.EndpointUpdate{URL: &off.URL}, 3); !errors.Is(err, webhook.ErrInvalidEndpoint) {
		t.Errorf("new url: %v", err)
	}
	disabled = false
	if _, err := f.hooks.UpdateEndpoint(t.Context(), f.db.Write(), e.ID, webhook.EndpointUpdate{Disabled: &disabled}, 3); err != nil {
		t.Fatal(err)
	}

	f.enqueue(t, webhook.Event{Type: "a"})
	if err := f.remove(t, e.ID); err != nil {
		t.Fatal(err)
	}
	if n := len(f.deliveries(t)); n != 0 {
		t.Errorf("%d deliveries left", n)
	}
	if err := f.remove(t, e.ID); !errors.Is(err, webhook.ErrNotFound) {
		t.Errorf("delete again: %v", err)
	}
}

// DeleteEndpoint runs in a transaction.
var _ func(context.Context, webhook.TxQuerier, string) error = (&webhook.Hooks{}).DeleteEndpoint

// Deleting an endpoint leaves no event behind that nobody else gets.
func TestDeleteEndpointEvents(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	gone, _ := f.endpoint(t, "http://127.0.0.1:1", "both", "one")
	f.endpoint(t, "http://127.0.0.1:1", "both")
	f.enqueue(t, webhook.Event{ID: "1", Type: "one"})
	f.enqueue(t, webhook.Event{ID: "2", Type: "both"})
	// A rollback takes the whole deletion back.
	undo := errors.New("undo")
	err := f.db.Tx(t.Context(), "delete", func(tx *sqlitedb.Tx) error {
		if err := f.hooks.DeleteEndpoint(t.Context(), tx, gone.ID); err != nil {
			return err
		}
		return undo
	})
	if !errors.Is(err, undo) || len(f.deliveries(t)) != 3 {
		t.Fatalf("after a rollback: %d deliveries, %v", len(f.deliveries(t)), err)
	}
	if err := f.hooks.DeleteEndpoint(t.Context(), nil, gone.ID); !errors.Is(err, webhook.ErrInvalidOption) {
		t.Errorf("nil querier: %v", err)
	}
	if err := f.remove(t, gone.ID); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := f.db.Read().QueryRowContext(t.Context(), "SELECT group_concat(id) FROM webhook_events").Scan(&left); err != nil || left != "2" {
		t.Fatalf("events %q left, %v", left, err)
	}
	if d := f.delivery(t); d.EventID != "2" {
		t.Errorf("delivery = %+v", d)
	}
}

func TestGeneratedSecret(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	e, first := f.endpoint(t, "http://127.0.0.1:1")
	second, err := f.hooks.RotateSecret(t.Context(), f.db.Write(), e.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{first, second.Reveal()} {
		rest, ok := strings.CutPrefix(s, "whsec_")
		raw, err := base64.RawURLEncoding.DecodeString(rest)
		if !ok || err != nil || len(raw) != 32 {
			t.Errorf("a secret of %d bytes, prefix %v, %v", len(raw), ok, err)
		}
	}
	if first == second.Reveal() {
		t.Error("the same secret twice")
	}
}

func TestImportedSecret(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	create := func(secret string) (webhook.EndpointInput, string, error) {
		in := webhook.EndpointInput{URL: r.URL, Events: []string{"*"}, Secret: redact.NewSecret(secret)}
		_, got, err := f.hooks.CreateEndpoint(t.Context(), f.db.Write(), in)
		return in, got.Reveal(), err
	}
	// Bytes that decoding, trimming or a text column would change.
	const secret = " whsec_c2VjcmV0\x00\xff= \n" //nolint:gosec // made up for the test
	in, got, err := create(secret)
	if err != nil || got != secret {
		t.Fatalf("returned another secret, %v", err)
	}
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	sent := <-r.got
	if want := webhook.Sign(start, sent.body, []byte(secret)); sent.header.Get("X-Webhook-Signature") != want {
		t.Errorf("signature = %s, want %s", sent.header.Get("X-Webhook-Signature"), want)
	}
	if s := fmt.Sprintf("%v %+v %#v", in, in, in) + f.logs.String(); strings.Contains(s, "whsec_c2V") {
		t.Error("the secret is formatted")
	}

	for _, n := range []int{webhook.MinSecretLen, webhook.MaxSecretLen} {
		if _, _, err := create(strings.Repeat("k", n)); err != nil {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
	for _, n := range []int{1, webhook.MinSecretLen - 1, webhook.MaxSecretLen + 1} {
		_, _, err := create(strings.Repeat("k", n))
		if !errors.Is(err, webhook.ErrInvalidEndpoint) {
			t.Errorf("%d bytes: %v", n, err)
		} else if n > 1 && strings.Contains(err.Error(), "kkkk") {
			t.Error("the error quotes the secret")
		}
	}
}

func TestInvalidEndpoints(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	h := f.open(t, netpolicy.Policy{})
	ok := []string{"*"}
	tests := []struct {
		name string
		in   webhook.EndpointInput
		also error
	}{
		{name: "http", in: webhook.EndpointInput{URL: "http://example.com", Events: ok}, also: netpolicy.ErrScheme},
		{name: "private", in: webhook.EndpointInput{URL: "https://10.0.0.1/", Events: ok}, also: netpolicy.ErrBlockedAddress},
		{name: "user", in: webhook.EndpointInput{URL: "https://u:p@example.com/", Events: ok}, also: netpolicy.ErrInvalidURL}, //nolint:gosec // a made-up password that must be refused
		{name: "unparsable", in: webhook.EndpointInput{URL: "https://example.com/%zz?token=hidden", Events: ok}},
		{name: "fragment", in: webhook.EndpointInput{URL: "https://example.com/#x", Events: ok}},
		{name: "long url", in: webhook.EndpointInput{URL: "https://example.com/" + strings.Repeat("a", 2048), Events: ok}},
		{name: "long description", in: webhook.EndpointInput{URL: "https://example.com", Description: strings.Repeat("a", 1025), Events: ok}},
		{name: "no events", in: webhook.EndpointInput{URL: "https://example.com"}},
		{name: "bad pattern", in: webhook.EndpointInput{URL: "https://example.com", Events: []string{"a*"}}},
		{name: "too many", in: webhook.EndpointInput{URL: "https://example.com", Events: slices.Repeat(ok, 101)}},
	}
	for _, tt := range tests {
		_, _, err := h.CreateEndpoint(t.Context(), f.db.Write(), tt.in)
		if !errors.Is(err, webhook.ErrInvalidEndpoint) || (tt.also != nil && !errors.Is(err, tt.also)) {
			t.Errorf("%s: %v", tt.name, err)
		}
		if err != nil && strings.Contains(err.Error(), "hidden") {
			t.Errorf("%s quotes the url: %v", tt.name, err)
		}
	}
}

func TestNoSecretInRowsLogsOrErrors(t *testing.T) {
	t.Parallel()
	f := newFixture(t, webhook.WithBackoff(backoff.Policy{Base: time.Minute}))
	r := newReceiver(t)
	r.status.Store(http.StatusInternalServerError)
	e, old := f.endpoint(t, r.URL+"/?token=query-marker")
	next, err := f.hooks.RotateSecret(t.Context(), f.db.Write(), e.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	// A transport error too. It comes from a fake: what a closed server gives
	// depends on whether the client still holds a connection to it. The client
	// wraps it with the URL.
	f.hooks.UseTransport(roundTripper(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("transport-error-marker")}
	}))
	f.clock.Advance(time.Minute)
	f.drain(t, 1)

	var stored strings.Builder
	for _, q := range []string{
		"SELECT hex(secret), CAST(secret AS TEXT), CAST(previous_secret AS TEXT) FROM webhook_endpoints",
		"SELECT last_error, state, lease_token FROM webhook_deliveries",
		"SELECT error, id, status FROM webhook_attempts",
		"SELECT CAST(body AS TEXT), id, type FROM webhook_events",
	} {
		rows, err := f.db.Read().QueryContext(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var a, b, c string
			if err := rows.Scan(&a, &b, &c); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&stored, a, b, c)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
	all := stored.String() + f.logs.String() + fmt.Sprintf("%v %+v", next, next) + slog.AnyValue(next).Resolve().String()
	for _, marker := range []string{old, next.Reveal(), "query-marker", "response-body-marker", "transport-error-marker"} {
		if strings.Contains(all, marker) {
			t.Errorf("%q leaked", marker[:6])
		}
	}
	if !strings.Contains(f.logs.String(), "connection failed") {
		t.Errorf("logs = %s", f.logs.String())
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type brokenSealer struct {
	sealer
	seal, open bool
}

func (b brokenSealer) Seal(aad, p []byte) ([]byte, error) {
	if b.seal {
		return nil, errors.New("no key")
	}
	return b.sealer.Seal(aad, p)
}

func (b brokenSealer) Open(aad, s []byte) ([]byte, error) {
	if b.open {
		return nil, errors.New("no key")
	}
	return b.sealer.Open(aad, s)
}

func TestBrokenSealer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	e, _ := f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})

	h, err := webhook.New(f.db, brokenSealer{sealer: newSealer(), seal: true, open: true}, local(), webhook.WithClock(f.clock))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.CreateEndpoint(t.Context(), f.db.Write(), webhook.EndpointInput{URL: r.URL, Events: []string{"*"}}); err == nil {
		t.Error("CreateEndpoint sealed")
	}
	if _, err := h.RotateSecret(t.Context(), f.db.Write(), e.ID, 0); err == nil {
		t.Error("RotateSecret sealed")
	}
	if n, err := h.Drain(t.Context()); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if d := f.delivery(t); d.LastError != "secret cannot be opened" || len(r.got) != 0 {
		t.Fatalf("delivery = %+v", d)
	}
}

func TestNewOptions(t *testing.T) {
	t.Parallel()
	db := newDB(t)
	tests := map[string]webhook.Option{
		"attempts":         webhook.WithMaxAttempts(0),
		"timeout":          webhook.WithTimeout(0),
		"concurrency":      webhook.WithConcurrency(0),
		"retention":        webhook.WithRetention(0),
		"backoff":          webhook.WithBackoff(backoff.Policy{Factor: 0.5}),
		"prefix":           webhook.WithHeaderPrefix("a b"),
		"signature header": webhook.WithSignatureHeader(""),
		"header clash":     webhook.WithSignatureHeader("x-webhook-event-id"),
		"table":            webhook.WithTables(webhook.Tables{Events: "a;b"}),
		"same table":       webhook.WithTables(webhook.Tables{Events: "WEBHOOK_ENDPOINTS"}),
	}
	for name, opt := range tests {
		if _, err := webhook.New(db, newSealer(), local(), opt); !errors.Is(err, webhook.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := webhook.New(nil, newSealer(), local()); !errors.Is(err, webhook.ErrInvalidOption) {
		t.Errorf("nil db: %v", err)
	}
	if _, err := webhook.New(db, nil, local()); !errors.Is(err, webhook.ErrInvalidOption) {
		t.Errorf("nil sealer: %v", err)
	}
	if _, err := webhook.New(db, newSealer(), local(), nil, webhook.WithClock(nil), webhook.WithTimeout(1e9), webhook.WithRetention(1e9)); err != nil {
		t.Error(err)
	}
}

func TestSchema(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := sqlitetest.Open(t)
	if err := webhook.VerifySchema(ctx, db.Read()); !errors.Is(err, webhook.ErrTableMissing) {
		t.Fatal(err)
	}
	for range 2 {
		if err := webhook.Install(ctx, db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	if err := webhook.VerifySchema(ctx, db.Read()); err != nil {
		t.Fatal(err)
	}

	custom := webhook.Tables{Endpoints: "a_endpoints", Events: "a_events", Deliveries: "a_deliveries", Attempts: "a_attempts"}
	ddl, err := webhook.SchemaFor(custom)
	if err != nil || strings.Contains(ddl, "webhook_") {
		t.Fatal(ddl, err)
	}
	if err := custom.Install(ctx, db.Write()); err != nil {
		t.Fatal(err)
	}
	h, err := webhook.New(db, newSealer(), local(), webhook.WithTables(custom))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{db: db, hooks: h}
	r := newReceiver(t)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "a"})
	f.drain(t, 1)
	if d := f.delivery(t); d.State != webhook.StateSucceeded {
		t.Fatal(d)
	}

	for name, ddl := range map[string]string{
		"loose":   "CREATE TABLE loose (id TEXT PRIMARY KEY, type TEXT NOT NULL, body BLOB NOT NULL, created_at INTEGER NOT NULL)",
		"columns": "CREATE TABLE columns (id TEXT PRIMARY KEY) STRICT",
	} {
		if _, err := db.Write().ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
		bad := webhook.Tables{Events: name}
		if err := bad.Install(ctx, db.Write()); !errors.Is(err, webhook.ErrSchemaMismatch) {
			t.Errorf("Install %s: %v", name, err)
		}
		if err := bad.Verify(ctx, db.Read()); !errors.Is(err, webhook.ErrSchemaMismatch) {
			t.Errorf("Verify %s: %v", name, err)
		}
	}

	bad := webhook.Tables{Events: "1"}
	for _, err := range []error{
		bad.Install(ctx, db.Write()), bad.Verify(ctx, db.Read()),
		webhook.Install(ctx, nil), webhook.VerifySchema(ctx, nil),
	} {
		if !errors.Is(err, webhook.ErrInvalidOption) {
			t.Error(err)
		}
	}
	if _, err := webhook.SchemaFor(bad); !errors.Is(err, webhook.ErrInvalidOption) {
		t.Error(err)
	}
}

func TestDatabaseErrors(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	q := f.db.Write()
	_, _, errCreate := f.hooks.CreateEndpoint(ctx, q, webhook.EndpointInput{URL: "http://127.0.0.1:1", Events: []string{"*"}})
	_, errList := f.hooks.Endpoints(ctx, q)
	_, errUpdate := f.hooks.UpdateEndpoint(ctx, q, "x", webhook.EndpointUpdate{}, 1)
	_, errDeliveries := f.hooks.Deliveries(ctx, q, webhook.DeliveryFilter{})
	_, errAttempts := f.hooks.Attempts(ctx, q, "x")
	_, errPurge := f.hooks.Purge(ctx, start)
	_, errRotate := f.hooks.RotateSecret(ctx, q, "x", 0)
	for i, err := range []error{errCreate, errList, errUpdate, errDeliveries, errAttempts, errPurge, errRotate} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%d: %v", i, err)
		}
	}
	err := f.db.Tx(t.Context(), "canceled", func(tx *sqlitedb.Tx) error {
		if _, err := f.hooks.Enqueue(ctx, tx, webhook.Event{Type: "a"}); !errors.Is(err, context.Canceled) {
			t.Errorf("enqueue: %v", err)
		}
		if err := f.hooks.DeleteEndpoint(ctx, tx, "x"); !errors.Is(err, context.Canceled) {
			t.Errorf("delete: %v", err)
		}
		if err := f.hooks.Retry(ctx, tx, "x"); !errors.Is(err, context.Canceled) {
			t.Errorf("retry: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
