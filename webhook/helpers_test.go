package webhook_test

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
	"github.com/aurimasniekis/go-x/webhook"
)

// sealer is AES-GCM with a fixed key.
type sealer struct{ aead cipher.AEAD }

func newSealer() sealer {
	block, err := aes.NewCipher(make([]byte, 32))
	if err != nil {
		panic(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err)
	}
	return sealer{aead}
}

func (s sealer) Seal(aad, plaintext []byte) ([]byte, error) {
	return s.aead.Seal(nil, nil, plaintext, aad), nil //nolint:gosec // this AEAD makes its own random nonce
}

func (s sealer) Open(aad, sealed []byte) ([]byte, error) {
	return s.aead.Open(nil, nil, sealed, aad)
}

// local allows the loopback receivers of the tests.
func local() netpolicy.Policy {
	return netpolicy.Policy{AllowPrivate: true, AllowHTTP: func(string) bool { return true }}
}

var start = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

type fixture struct {
	db    *sqlitedb.DB
	clock *clock.Fake
	hooks *webhook.Hooks
	logs  *logBuffer
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func newDB(t *testing.T) *sqlitedb.DB {
	t.Helper()
	db := sqlitetest.Open(t)
	if err := webhook.Install(t.Context(), db.Write()); err != nil {
		t.Fatal(err)
	}
	return db
}

func newFixture(t *testing.T, opts ...webhook.Option) *fixture {
	t.Helper()
	f := &fixture{db: newDB(t), clock: clock.NewFake(start), logs: &logBuffer{}}
	f.hooks = f.open(t, local(), opts...)
	return f
}

func (f *fixture) open(t *testing.T, p netpolicy.Policy, opts ...webhook.Option) *webhook.Hooks {
	t.Helper()
	base := []webhook.Option{webhook.WithClock(f.clock), webhook.WithLogger(slog.New(slog.NewTextHandler(f.logs, nil)))}
	h, err := webhook.New(f.db, newSealer(), p, append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (f *fixture) endpoint(t *testing.T, url string, events ...string) (webhook.Endpoint, string) {
	t.Helper()
	if len(events) == 0 {
		events = []string{"*"}
	}
	e, secret, err := f.hooks.CreateEndpoint(t.Context(), f.db.Write(), webhook.EndpointInput{URL: url, Events: events})
	if err != nil {
		t.Fatal(err)
	}
	return e, secret.Reveal()
}

// remove deletes an endpoint in a transaction.
func (f *fixture) remove(t *testing.T, id string) error {
	t.Helper()
	return f.db.Tx(t.Context(), "delete", func(tx *sqlitedb.Tx) error {
		return f.hooks.DeleteEndpoint(t.Context(), tx, id)
	})
}

func (f *fixture) pace(t *testing.T) (p string) {
	t.Helper()
	if err := f.db.Read().QueryRowContext(t.Context(), "SELECT pace FROM webhook_endpoints").Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

func (f *fixture) setPace(t *testing.T, p string) {
	t.Helper()
	if _, err := f.db.Write().ExecContext(t.Context(), "UPDATE webhook_endpoints SET pace = ?", p); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) enqueue(t *testing.T, e webhook.Event) string {
	t.Helper()
	return enqueue(t, f.db, f.hooks, e)
}

func enqueue(t *testing.T, db *sqlitedb.DB, h *webhook.Hooks, e webhook.Event) string {
	t.Helper()
	var id string
	err := db.Tx(t.Context(), "enqueue", func(tx *sqlitedb.Tx) error {
		var err error
		id, err = h.Enqueue(t.Context(), tx, e)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *fixture) drain(t *testing.T, want int) {
	t.Helper()
	n, err := f.hooks.Drain(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n != want {
		t.Fatalf("sent %d, want %d", n, want)
	}
}

func (f *fixture) deliveries(t *testing.T) []webhook.Delivery {
	t.Helper()
	d, err := f.hooks.Deliveries(t.Context(), f.db.Read(), webhook.DeliveryFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *fixture) delivery(t *testing.T) webhook.Delivery {
	t.Helper()
	d := f.deliveries(t)
	if len(d) != 1 {
		t.Fatalf("%d deliveries, want 1", len(d))
	}
	return d[0]
}

type request struct {
	header http.Header
	body   []byte
}

// receiver is an HTTP server that records requests and answers status.
type receiver struct {
	*httptest.Server
	status     atomic.Int64
	retryAfter atomic.Value
	got        chan request
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	r := &receiver{got: make(chan request, 100)}
	r.status.Store(http.StatusOK)
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.got <- request{req.Header.Clone(), body}
		if v, ok := r.retryAfter.Load().(string); ok {
			w.Header().Set("Retry-After", v)
		}
		w.WriteHeader(int(r.status.Load()))
		_, _ = io.WriteString(w, "response-body-marker")
	}))
	t.Cleanup(r.Close)
	return r
}

// blocking is a server that holds every request until its sender gives up or
// the test ends, and reports each arrival.
func blocking(t *testing.T) (url string, arrived chan struct{}) {
	t.Helper()
	arrived = make(chan struct{}, 100)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		_, _ = io.ReadAll(req.Body) // or the server never notices the client leaving
		arrived <- struct{}{}
		select {
		case <-req.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv.URL, arrived
}
