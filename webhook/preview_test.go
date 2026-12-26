package webhook_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/webhook"
)

// content is the bytes PurgePreview counts, over all rows.
func (f *fixture) content(t *testing.T) (n int64) {
	t.Helper()
	err := f.db.Read().QueryRowContext(t.Context(), `SELECT
(SELECT ifnull(sum(octet_length(id) + octet_length(event_id) + octet_length(endpoint_id) + octet_length(state)
  + octet_length(lease_token) + octet_length(last_error)), 0) FROM webhook_deliveries)
+ (SELECT ifnull(sum(octet_length(id) + octet_length(delivery_id) + octet_length(error)), 0) FROM webhook_attempts)
+ (SELECT ifnull(sum(octet_length(id) + octet_length(type) + octet_length(body)), 0) FROM webhook_events)`).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPurgePreview(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ok, bad := newReceiver(t), newReceiver(t)
	bad.status.Store(http.StatusGone)
	f.endpoint(t, ok.URL)
	broken, _ := f.endpoint(t, bad.URL, "shared.*", "failed.*")
	waiting, _ := f.endpoint(t, "http://127.0.0.1:9", "kept.*")

	f.enqueue(t, webhook.Event{Type: "shared.old", Data: "both finish: the event goes"})
	f.enqueue(t, webhook.Event{Type: "kept.old", Data: "one delivery waits: the event stays"})
	disabled := true
	f.update(t, waiting, webhook.EndpointUpdate{Disabled: &disabled})
	f.drain(t, 3)
	f.clock.Advance(time.Hour)
	f.enqueue(t, webhook.Event{Type: "failed.new", EndpointID: broken.ID})
	f.drain(t, 1)

	before := start.Add(time.Minute)
	content := f.content(t)
	count, bytes, err := f.hooks.PurgePreview(t.Context(), before)
	if err != nil {
		t.Fatal(err)
	}
	if f.content(t) != content {
		t.Fatal("the preview removed something")
	}
	purged, err := f.hooks.Purge(t.Context(), before)
	if err != nil {
		t.Fatal(err)
	}
	if removed := content - f.content(t); count != 3 || purged != count || bytes != removed || bytes == 0 {
		t.Errorf("preview %d deliveries, %d bytes; purge %d, %d", count, bytes, purged, removed)
	}
	count, bytes, err = f.hooks.PurgePreview(t.Context(), before)
	if count != 0 || bytes != 0 || err != nil {
		t.Errorf("after: %d, %d, %v", count, bytes, err)
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.hooks.PurgePreview(t.Context(), before); err == nil {
		t.Error("no error from a closed database")
	}
}
