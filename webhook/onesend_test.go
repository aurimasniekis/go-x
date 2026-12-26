package webhook_test

import (
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/webhook"
)

func TestEnqueueToOneEndpoint(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	matching, target := newReceiver(t), newReceiver(t)
	f.endpoint(t, matching.URL, "*")
	e, _ := f.endpoint(t, target.URL, "order.paid")

	id := f.enqueue(t, webhook.Event{ID: "test-1", Type: "webhook.test", EndpointID: e.ID})
	f.drain(t, 1)
	if len(matching.got) != 0 || len(target.got) != 1 {
		t.Fatalf("requests: other %d, target %d", len(matching.got), len(target.got))
	}
	if got := (<-target.got).header.Get("X-Webhook-Event-Id"); got != id {
		t.Errorf("event id %q, want %q", got, id)
	}

	// An ID is taken for every target.
	for _, endpoint := range []string{e.ID, ""} {
		err := f.db.Tx(t.Context(), "again", func(tx *sqlitedb.Tx) error {
			_, err := f.hooks.Enqueue(t.Context(), tx, webhook.Event{ID: id, Type: "webhook.test", EndpointID: endpoint})
			return err
		})
		if !errors.Is(err, webhook.ErrDuplicate) {
			t.Errorf("endpoint %q: %v, want ErrDuplicate", endpoint, err)
		}
	}

	// A retry goes to the same endpoint only.
	d := f.delivery(t)
	err := f.db.Tx(t.Context(), "retry", func(tx *sqlitedb.Tx) error { return f.hooks.Retry(t.Context(), tx, d.ID) })
	if err != nil {
		t.Fatal(err)
	}
	f.drain(t, 1)
	if len(matching.got) != 0 || len(target.got) != 1 {
		t.Fatalf("after retry: other %d, target %d", len(matching.got), len(target.got))
	}
}

func TestEnqueueToUnusableEndpoint(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.endpoint(t, "http://127.0.0.1:9")
	off, _ := f.endpoint(t, "http://127.0.0.1:9")
	disabled := true
	if _, err := f.hooks.UpdateEndpoint(t.Context(), f.db.Write(), off.ID, webhook.EndpointUpdate{Disabled: &disabled}, off.Version); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, endpoint string
		want           error
		code           apperr.Code
	}{
		{"unknown", "whe_unknown", webhook.ErrNotFound, apperr.CodeNotFound},
		{"disabled", off.ID, webhook.ErrEndpointDisabled, apperr.CodeConflict},
	}
	for _, tt := range tests {
		err := f.db.Tx(t.Context(), "enqueue", func(tx *sqlitedb.Tx) error {
			_, err := f.hooks.Enqueue(t.Context(), tx, webhook.Event{Type: "webhook.test", EndpointID: tt.endpoint})
			return err
		})
		if !errors.Is(err, tt.want) || apperr.CodeOf(err) != tt.code {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
	if d := f.deliveries(t); len(d) != 0 {
		t.Errorf("%d deliveries stored", len(d))
	}
}
