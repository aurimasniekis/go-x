package webhook_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/redact"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/webhook"
)

// must stops an example on an error.
func must(err error) {
	if err != nil {
		panic(err)
	}
}

// open returns a Hooks over a new database. A real service uses
// keyring.Keyring.Sealer and a zero netpolicy.Policy; the local policy here
// only lets the examples reach their loopback receivers.
func open(ctx context.Context) (*sqlitedb.DB, *webhook.Hooks, func()) {
	dir, err := os.MkdirTemp("", "webhook")
	must(err)
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	must(err)
	must(webhook.Install(ctx, db.Write()))
	policy := netpolicy.Policy{AllowPrivate: true, AllowHTTP: func(string) bool { return true }}
	hooks, err := webhook.New(db, newSealer(), policy)
	must(err)
	return db, hooks, func() {
		_ = db.Close()
		_ = os.RemoveAll(dir)
	}
}

// An event is enqueued in the transaction of the change that caused it, sent
// by Run and checked by the receiver.
func Example() {
	ctx, cancel := context.WithCancel(context.Background())
	db, hooks, closeAll := open(ctx)
	defer closeAll()

	secrets := make(chan string, 1)
	received := make(chan string)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		secret := <-secrets
		err := webhook.Verify([]byte(secret), r.Header.Get(webhook.DefaultSignatureHeader), body, time.Now(), 0)
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var event struct {
			Type string
			Data map[string]string
		}
		_ = json.Unmarshal(body, &event)
		received <- event.Type + " " + event.Data["name"]
	}))
	defer receiver.Close()

	_, secret, err := hooks.CreateEndpoint(ctx, db.Write(), webhook.EndpointInput{
		URL:    receiver.URL,
		Events: []string{"user.*"},
	})
	must(err)
	secrets <- secret.Reveal() // give it to the receiver, once

	done := make(chan error, 1)
	go func() { done <- hooks.Run(ctx) }()

	err = db.Tx(ctx, "create user", func(tx *sqlitedb.Tx) error {
		// ... insert the user with tx ...
		_, err := hooks.Enqueue(ctx, tx, webhook.Event{Type: "user.created", Data: map[string]string{"name": "alice"}})
		return err
	})
	must(err)

	fmt.Println(<-received)
	cancel()
	fmt.Println(errors.Is(<-done, context.Canceled))
	// Output:
	// user.created alice
	// true
}

// The network rules live in the application's settings and can change while
// deliveries wait.
func ExampleWithNetworkPolicy() {
	ctx := context.Background()
	db, _, closeAll := open(ctx)
	defer closeAll()

	// A real application reads its settings through a read connection.
	var allowLocal atomic.Bool
	rules := func(context.Context) (netpolicy.Policy, error) {
		if !allowLocal.Load() {
			return netpolicy.Policy{}, nil // https to public addresses only
		}
		return netpolicy.Policy{AllowPrivate: true, AllowHTTP: func(string) bool { return true }}, nil
	}
	hooks, err := webhook.New(db, newSealer(), netpolicy.Policy{}, webhook.WithNetworkPolicy(rules))
	must(err)

	in := webhook.EndpointInput{URL: "http://127.0.0.1:9/hook", Events: []string{"*"}}
	_, _, err = hooks.CreateEndpoint(ctx, db.Write(), in)
	fmt.Println(errors.Is(err, webhook.ErrInvalidEndpoint))

	allowLocal.Store(true) // the setting changed
	_, _, err = hooks.CreateEndpoint(ctx, db.Write(), in)
	fmt.Println(err)
	// Output:
	// true
	// <nil>
}

func ExampleVerify() {
	secret, body := []byte("secret"), []byte(`{"id":"whv_1"}`)
	at := time.Unix(1700000000, 0)
	header := webhook.Sign(at, body, secret)

	fmt.Println(webhook.Verify(secret, header, body, at.Add(time.Minute), 0))
	fmt.Println(webhook.Verify(secret, header, body, at.Add(time.Hour), 0))
	fmt.Println(webhook.Verify([]byte("other"), header, body, at, 0))
	// Output:
	// <nil>
	// signature expired: webhook: signature outside the time tolerance
	// signature mismatch: webhook: signature mismatch
}

// An application that moves its own webhooks to this module keeps each
// receiver's secret and sends the body it always sent.
func ExampleHooks_CreateEndpoint() {
	ctx := context.Background()
	db, hooks, closeAll := open(ctx)
	defer closeAll()

	_, secret, err := hooks.CreateEndpoint(ctx, db.Write(), webhook.EndpointInput{
		URL:    "http://127.0.0.1:9/hook",
		Events: []string{"user.*"},
		Secret: redact.NewSecret("the-receivers-existing-secret"),
	})
	must(err)
	fmt.Println(secret, secret.Reveal() == "the-receivers-existing-secret")

	err = db.Tx(ctx, "create user", func(tx *sqlitedb.Tx) error {
		id, err := hooks.Enqueue(ctx, tx, webhook.Event{
			ID:   "evt-1", // also in the body, where it is signed
			Type: "user.created",
			Body: []byte(`{"specversion":"1.0","id":"evt-1","type":"user.created","source":"/users","data":{"name":"alice"}}`),
		})
		fmt.Println(id)
		return err
	})
	must(err)
	// Output:
	// [REDACTED] true
	// evt-1
}

func ExampleSign() {
	// Two secrets, as during a rotation.
	header := webhook.Sign(time.Unix(1700000000, 0), []byte("{}"), []byte("new"), []byte("old"))
	for part := range strings.SplitSeq(header, ",") {
		key, _, _ := strings.Cut(part, "=")
		fmt.Println(key)
	}
	// Output:
	// t
	// v1
	// v1
}

// Endpoints are changed with the version they were read at, and secrets are
// rotated with an overlap so the receiver can switch at any point.
func ExampleHooks_UpdateEndpoint() {
	ctx := context.Background()
	db, hooks, closeAll := open(ctx)
	defer closeAll()

	endpoint, _, err := hooks.CreateEndpoint(ctx, db.Write(), webhook.EndpointInput{
		URL: "http://127.0.0.1:9/hook", Events: []string{"order.paid"},
	})
	must(err)
	disabled := true
	endpoint, err = hooks.UpdateEndpoint(ctx, db.Write(), endpoint.ID, webhook.EndpointUpdate{Disabled: &disabled}, endpoint.Version)
	must(err)
	fmt.Println(endpoint.Version, endpoint.DisabledAt.IsZero())

	secret, err := hooks.RotateSecret(ctx, db.Write(), endpoint.ID, 24*time.Hour)
	must(err)
	fmt.Println(secret, secret.Reveal()[:6])

	list, err := hooks.Endpoints(ctx, db.Read())
	must(err)
	fmt.Println(len(list), list[0].Events)
	err = db.Tx(ctx, "delete endpoint", func(tx *sqlitedb.Tx) error {
		return hooks.DeleteEndpoint(ctx, tx, endpoint.ID)
	})
	must(err)
	// Output:
	// 2 false
	// [REDACTED] whsec_
	// 1 [order.paid]
}

// Failed deliveries can be listed with their attempts and sent again.
func ExampleHooks_Retry() {
	ctx := context.Background()
	db, hooks, closeAll := open(ctx)
	defer closeAll()

	_, _, err := hooks.CreateEndpoint(ctx, db.Write(), webhook.EndpointInput{URL: "http://127.0.0.1:9", Events: []string{"*"}})
	must(err)
	err = db.Tx(ctx, "enqueue", func(tx *sqlitedb.Tx) error {
		_, err := hooks.Enqueue(ctx, tx, webhook.Event{Type: "order.paid"})
		return err
	})
	must(err)

	deliveries, err := hooks.Deliveries(ctx, db.Read(), webhook.DeliveryFilter{State: webhook.StatePending})
	must(err)
	for i := range deliveries {
		d := &deliveries[i]
		attempts, err := hooks.Attempts(ctx, db.Read(), d.ID)
		must(err)
		fmt.Println(d.EventType, d.State, len(attempts))
		err = db.Tx(ctx, "retry", func(tx *sqlitedb.Tx) error { return hooks.Retry(ctx, tx, d.ID) })
		must(err)
	}
	purged, err := hooks.Purge(ctx, time.Now().Add(-24*time.Hour))
	must(err)
	fmt.Println("purged", purged)
	// Output:
	// order.paid pending 0
	// purged 0
}

// A "send a test event" button reaches one endpoint, whatever it subscribes
// to. An unknown or disabled endpoint is refused.
func ExampleHooks_Enqueue_oneEndpoint() {
	ctx := context.Background()
	db, hooks, closeAll := open(ctx)
	defer closeAll()

	endpoint, _, err := hooks.CreateEndpoint(ctx, db.Write(), webhook.EndpointInput{
		URL: "http://127.0.0.1:9/hook", Events: []string{"order.paid"},
	})
	must(err)
	test := func(id string) error {
		return db.Tx(ctx, "test webhook", func(tx *sqlitedb.Tx) error {
			_, err := hooks.Enqueue(ctx, tx, webhook.Event{Type: "webhook.test", EndpointID: id})
			return err
		})
	}
	must(test(endpoint.ID))
	fmt.Println(errors.Is(test("whe_unknown"), webhook.ErrNotFound))

	disabled := true
	_, err = hooks.UpdateEndpoint(ctx, db.Write(), endpoint.ID, webhook.EndpointUpdate{Disabled: &disabled}, endpoint.Version)
	must(err)
	fmt.Println(errors.Is(test(endpoint.ID), webhook.ErrEndpointDisabled))

	queued, err := hooks.Deliveries(ctx, db.Read(), webhook.DeliveryFilter{EndpointID: endpoint.ID})
	must(err)
	fmt.Println(len(queued), queued[0].EventType)
	// Output:
	// true
	// true
	// 1 webhook.test
}

// An endpoint can have its own send timeout and number of attempts. A pointer
// to zero in an update clears a value.
func ExampleEndpoint_limits() {
	ctx := context.Background()
	db, hooks, closeAll := open(ctx)
	defer closeAll()

	endpoint, _, err := hooks.CreateEndpoint(ctx, db.Write(), webhook.EndpointInput{
		URL: "http://127.0.0.1:9/hook", Events: []string{"*"},
		Timeout: 30 * time.Second, MaxAttempts: 3,
	})
	must(err)
	fmt.Println(endpoint.Timeout, endpoint.MaxAttempts)

	var moduleSetting time.Duration
	endpoint, err = hooks.UpdateEndpoint(ctx, db.Write(), endpoint.ID, webhook.EndpointUpdate{Timeout: &moduleSetting}, endpoint.Version)
	must(err)
	fmt.Println(endpoint.Timeout, endpoint.MaxAttempts)
	// Output:
	// 30s 3
	// 0s 3
}

// The hook writes to the application's change feed in the transaction that
// records the attempt, and wakes the readers of the feed after it commits.
func ExampleWithAttemptHook() {
	ctx, cancel := context.WithCancel(context.Background())
	db, _, closeAll := open(ctx)
	defer closeAll()
	_, err := db.Write().ExecContext(ctx, "CREATE TABLE changes (delivery_id TEXT NOT NULL, state TEXT NOT NULL)")
	must(err)

	changed := make(chan webhook.Delivery, 1)
	policy := netpolicy.Policy{AllowPrivate: true, AllowHTTP: func(string) bool { return true }}
	hooks, err := webhook.New(db, newSealer(), policy, webhook.WithAttemptHook(
		func(ctx context.Context, q webhook.TxQuerier, d webhook.Delivery, _ webhook.Attempt) error {
			q.AfterCommit(func() { changed <- d })
			_, err := q.ExecContext(ctx, "INSERT INTO changes (delivery_id, state) VALUES (?, ?)", d.ID, d.State)
			return err
		}))
	must(err)
	receiver := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer receiver.Close()
	_, _, err = hooks.CreateEndpoint(ctx, db.Write(), webhook.EndpointInput{URL: receiver.URL, Events: []string{"*"}})
	must(err)

	done := make(chan error, 1)
	go func() { done <- hooks.Run(ctx) }()
	err = db.Tx(ctx, "enqueue", func(tx *sqlitedb.Tx) error {
		_, err := hooks.Enqueue(ctx, tx, webhook.Event{Type: "order.paid"})
		return err
	})
	must(err)

	d := <-changed
	fmt.Println(d.EventType, d.State, d.LastStatus)
	cancel()
	fmt.Println(errors.Is(<-done, context.Canceled))
	// Output:
	// order.paid succeeded 200
	// true
}

// PurgePreview shows what Purge with the same cutoff removes.
func ExampleHooks_PurgePreview() {
	ctx := context.Background()
	_, hooks, closeAll := open(ctx)
	defer closeAll()

	before := time.Now().Add(-30 * 24 * time.Hour)
	deliveries, bytes, err := hooks.PurgePreview(ctx, before)
	must(err)
	fmt.Println(deliveries, bytes)

	// ... show the numbers, and on confirmation, with the same cutoff:
	removed, err := hooks.Purge(ctx, before)
	must(err)
	fmt.Println(removed == deliveries)
	// Output:
	// 0 0
	// true
}

// SchemaFor gives the statements for a migration with other table names.
func ExampleSchemaFor() {
	ddl, err := webhook.SchemaFor(webhook.Tables{Endpoints: "hook_endpoints"})
	must(err)
	fmt.Println(strings.SplitN(ddl, " (", 2)[0])
	// Output: CREATE TABLE IF NOT EXISTS hook_endpoints
}
