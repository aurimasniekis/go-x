package webhook_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/webhook"
)

// A pace written by a later version counts as slow.
func TestUnknownPaceIsSlow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.endpoint(t, "http://127.0.0.1:1")
	f.enqueue(t, webhook.Event{Type: "a"})
	f.setPace(t, "later")

	if _, ok, err := f.hooks.ClaimWithRoom(t.Context(), false); ok || err != nil {
		t.Fatalf("claimed without room for a slow endpoint: %v, %v", ok, err)
	}
	if got, ok, err := f.hooks.ClaimWithRoom(t.Context(), true); got != "slow" || !ok || err != nil {
		t.Fatalf("claim = %q, %v, %v", got, ok, err)
	}
}

func TestNewURLForgetsThePace(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	old, moved, note := "http://127.0.0.1:1/old", "http://127.0.0.1:1/new", "n"
	e, _ := f.endpoint(t, old)
	f.setPace(t, "slow")
	update := func(in webhook.EndpointUpdate) {
		t.Helper()
		var err error
		e, err = f.hooks.UpdateEndpoint(t.Context(), f.db.Write(), e.ID, in, e.Version)
		if err != nil {
			t.Fatal(err)
		}
	}

	update(webhook.EndpointUpdate{Description: &note})
	update(webhook.EndpointUpdate{URL: &old})
	if got := f.pace(t); got != "slow" {
		t.Fatalf("pace = %q with the same URL", got)
	}
	update(webhook.EndpointUpdate{URL: &moved})
	if got := f.pace(t); got != "new" {
		t.Fatalf("pace = %q with a new URL", got)
	}

	// A send to the old URL that ends after the change is not about the new one.
	f.enqueue(t, webhook.Event{Type: "a"})
	deliver, ok, err := f.hooks.ClaimOne(t.Context())
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	update(webhook.EndpointUpdate{URL: &old})
	deliver()
	if got := f.pace(t); got != "new" {
		t.Errorf("pace = %q after a send to the replaced URL", got)
	}
}
