package webhook_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/webhook"
)

// changes adds the application's change feed, a table with one unique column.
func (f *fixture) changes(t *testing.T) {
	t.Helper()
	if _, err := f.db.Write().ExecContext(t.Context(), "CREATE TABLE changes (delivery_id TEXT NOT NULL UNIQUE)"); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) count(t *testing.T, table string) (n int) {
	t.Helper()
	if err := f.db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAttemptHook(t *testing.T) {
	t.Parallel()
	var (
		gotDelivery []webhook.Delivery
		gotAttempt  []webhook.Attempt
		committed   int
	)
	f := newFixture(t, webhook.WithAttemptHook(func(ctx context.Context, q webhook.TxQuerier, d webhook.Delivery, a webhook.Attempt) error {
		gotDelivery, gotAttempt = append(gotDelivery, d), append(gotAttempt, a)
		q.AfterCommit(func() { committed++ })
		_, err := q.ExecContext(ctx, "INSERT INTO changes VALUES (?)", d.ID)
		return err
	}), webhook.WithAttemptHook(nil))
	f.changes(t)
	r := newReceiver(t)
	r.status.Store(http.StatusInternalServerError)
	f.endpoint(t, r.URL)
	f.enqueue(t, webhook.Event{Type: "order.paid"})
	f.drain(t, 1)

	d := f.delivery(t)
	attempts, err := f.hooks.Attempts(t.Context(), f.db.Read(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(gotDelivery, []webhook.Delivery{d}) {
		t.Errorf("hook got %+v, stored %+v", gotDelivery, d)
	}
	if !slices.Equal(gotAttempt, attempts) {
		t.Errorf("hook got %+v, stored %+v", gotAttempt, attempts)
	}
	if n := f.count(t, "changes"); n != 1 || committed != 1 {
		t.Errorf("changes %d, after commit %d", n, committed)
	}
}

// Whatever the hook does, the request that was sent is recorded once and the
// delivery follows its usual schedule.
func TestFailingAttemptHook(t *testing.T) {
	t.Parallel()
	insert := func(ctx context.Context, q webhook.TxQuerier, query string) error {
		_, err := q.ExecContext(ctx, query, "x")
		return err
	}
	tests := []struct {
		name string
		hook webhook.AttemptHook
		log  string
	}{
		{"error", func(ctx context.Context, q webhook.TxQuerier, _ webhook.Delivery, _ webhook.Attempt) error {
			if err := insert(ctx, q, "INSERT INTO changes VALUES (?)"); err != nil {
				return err
			}
			return errors.New("feed is closed")
		}, "feed is closed"},
		{"panic", func(ctx context.Context, q webhook.TxQuerier, _ webhook.Delivery, _ webhook.Attempt) error {
			_ = insert(ctx, q, "INSERT INTO changes VALUES (?)")
			panic("feed is gone")
		}, "feed is gone"},
		// The statement ends the transaction and the hook does not say so.
		{"rolled back", func(ctx context.Context, q webhook.TxQuerier, _ webhook.Delivery, _ webhook.Attempt) error {
			_ = insert(ctx, q, "INSERT INTO changes VALUES (?)")
			_ = insert(ctx, q, "INSERT OR ROLLBACK INTO changes VALUES (?)")
			return nil
		}, "attempt hook failed"},
		{"commit fails", func(ctx context.Context, q webhook.TxQuerier, _ webhook.Delivery, _ webhook.Attempt) error {
			return insert(ctx, q, "INSERT INTO orphans VALUES (?)")
		}, "attempt hook failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls, committed := 0, 0
			f := newFixture(t, webhook.WithMaxAttempts(2), webhook.WithAttemptHook(
				func(ctx context.Context, q webhook.TxQuerier, d webhook.Delivery, a webhook.Attempt) error {
					calls++
					q.AfterCommit(func() { committed++ })
					return tt.hook(ctx, q, d, a)
				}))
			f.changes(t)
			_, err := f.db.Write().ExecContext(t.Context(),
				"CREATE TABLE orphans (id TEXT REFERENCES webhook_events (id) DEFERRABLE INITIALLY DEFERRED)")
			if err != nil {
				t.Fatal(err)
			}
			r := newReceiver(t)
			r.status.Store(http.StatusInternalServerError)
			f.endpoint(t, r.URL)
			f.enqueue(t, webhook.Event{Type: "order.paid"})
			for _, want := range []int{1, 1, 0} {
				f.drain(t, want)
				f.clock.Advance(24 * time.Hour)
			}
			d := f.delivery(t)
			if d.State != webhook.StateFailed || d.Attempts != 2 || d.LastStatus != http.StatusInternalServerError {
				t.Errorf("delivery %+v", d)
			}
			if n := f.count(t, "webhook_attempts"); n != 2 {
				t.Errorf("%d attempts recorded, want 2", n)
			}
			if n := f.count(t, "changes") + f.count(t, "orphans"); n != 0 || calls != 2 || committed != 0 {
				t.Errorf("hook rows %d, calls %d, after commit %d", n, calls, committed)
			}
			if !strings.Contains(f.logs.String(), tt.log) {
				t.Errorf("log lacks %q:\n%s", tt.log, f.logs)
			}
		})
	}
}
