// Package audittest checks that an [audit.Sink] keeps events intact.
//
// Run it from a test of your sink with a function that builds a fresh sink
// and a way to read back what it stored:
//
//	func TestSink(t *testing.T) {
//	    audittest.Run(t, func(t *testing.T) audittest.Harness {
//	        db := openTestDB(t)
//	        return audittest.Harness{
//	            Sink:   NewSink(db),
//	            Events: func(ctx context.Context) ([]audit.Event, error) { return readAll(ctx, db) },
//	        }
//	    })
//	}
//
// The cases cover a full event, a minimal one, quoting and Unicode, nested
// details, write order, concurrent writes and callers that change an
// event's details map after writing it. Sinks that implement audit.TxSink
// also run the transactional cases with a fake audit.Querier. Run calls t.Parallel in each case
// and builds a new harness for each.
package audittest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
)

// Harness is one sink under test.
type Harness struct {
	// Sink is the sink under test. Required.
	Sink audit.Sink
	// Events returns every event the sink stored so far. Required.
	Events func(ctx context.Context) ([]audit.Event, error)
	// TimePrecision is the precision the sink keeps times with, such as
	// time.Millisecond for a column of Unix milliseconds. Times are
	// compared after truncating both sides to it. Zero means exact.
	TimePrecision time.Duration
	// Unordered says that Events may return events in another order than
	// they were written. They are then matched by ID.
	Unordered bool
}

// Run runs the conformance cases as subtests of t, calling newHarness once
// per case. It fails a case when a read-back event differs from the event
// written, field by field; details are compared by their JSON encoding, so
// a sink may decode numbers as float64.
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	t.Helper()
	cases := []struct {
		name string
		run  func(t *testing.T, h Harness)
	}{
		{"full event", testFull},
		{"minimal event", testMinimal},
		{"quoting and unicode", testQuoting},
		{"nested details", testNested},
		{"order", testOrder},
		{"concurrent writes", testConcurrent},
		{"caller changes details after write", testMutation},
		{"transaction write", testTx},
		{"transaction querier error", testTxError},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Helper()
			t.Parallel()
			h := newHarness(t)
			if h.Sink == nil || h.Events == nil {
				t.Fatal("audittest: Harness.Sink and Harness.Events are required")
			}
			c.run(t, h)
		})
	}
}

// base is the time of every event the cases write; its nanoseconds catch
// sinks that round times without saying so in TimePrecision.
func base() time.Time {
	return time.Date(2026, time.March, 4, 5, 6, 7, 891234567, time.UTC)
}

// Full returns an event with every field set, for tests of your own. Each
// call returns a new details map.
func Full() audit.Event {
	return audit.Event{
		ID:      "01JNMXN8R3D9W0V6QKZB5T7H2A",
		Time:    base(),
		Action:  "project.update",
		Outcome: audit.OutcomeDenied,
		Reason:  "missing_permission",
		Actor:   audit.Actor{Kind: audit.KindUser, ID: "user-1", Name: "alice", Via: "oauth", Run: "run-3", Channel: "ops"},
		Target:  audit.Target{Kind: "project", ID: "project-7", Name: "Example project"},
		Meta: audit.Meta{
			RequestID:     "req-42",
			CorrelationID: "trace-9",
			IP:            netip.MustParseAddr("2001:db8::1"),
			UserAgent:     "example-client/1.0",
			Via:           "http",
		},
		Details: map[string]any{"field": "name", "count": 3, "dry_run": false},
	}
}

func testFull(t *testing.T, h Harness) {
	t.Helper()
	want := Full()
	write(t, h, want)
	check(t, h, want)
}

func testMinimal(t *testing.T, h Harness) {
	t.Helper()
	want := audit.Event{ID: "min-1", Time: base(), Action: "user.login", Outcome: audit.OutcomeSuccess}
	write(t, h, want)
	check(t, h, want)
}

func testQuoting(t *testing.T, h Harness) {
	t.Helper()
	want := Full()
	want.Reason = "quote \" back\\slash <tag> & amp\nnew line\ttab"
	want.Actor.Name = "Žemaitė 名前 😀"
	want.Target.Name = "{\"not\": \"json\"}"
	want.Meta.UserAgent = "Mozilla/5.0 (X11; \x01 control)"
	want.Meta.IP = netip.MustParseAddr("192.0.2.10")
	want.Details = map[string]any{"text": "line one\nline two \"quoted\"", "unicode": "ąčę ✓"}
	write(t, h, want)
	check(t, h, want)
}

func testNested(t *testing.T, h Harness) {
	t.Helper()
	want := Full()
	want.Details = map[string]any{
		"changes": map[string]any{
			"name":  map[string]any{"from": "old", "to": "new"},
			"tags":  []any{"a", "b"},
			"limit": map[string]any{"from": nil, "to": 10.5},
		},
		"ids": []any{1, 2, 3},
	}
	write(t, h, want)
	check(t, h, want)
}

func testOrder(t *testing.T, h Harness) {
	t.Helper()
	const n = 20
	want := make([]audit.Event, n)
	for i := range want {
		want[i] = audit.Event{
			ID:      fmt.Sprintf("order-%02d", i),
			Time:    base().Add(time.Duration(i) * time.Second),
			Action:  "item.create",
			Outcome: audit.OutcomeSuccess,
			Target:  audit.Target{Kind: "item", ID: strconv.Itoa(i)},
		}
		write(t, h, want[i])
	}
	check(t, h, want...)
}

func testConcurrent(t *testing.T, h Harness) {
	t.Helper()
	const workers, each = 8, 25
	want := make([]audit.Event, 0, workers*each)
	for w := range workers {
		for i := range each {
			want = append(want, audit.Event{
				ID:      fmt.Sprintf("w%d-%02d", w, i),
				Time:    base(),
				Action:  "item.touch",
				Outcome: audit.OutcomeSuccess,
				Details: map[string]any{"worker": w, "i": i},
			})
		}
	}
	errs := make(chan error, len(want))
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range each {
				errs <- h.Sink.Write(t.Context(), want[w*each+i])
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Write: %v", err)
		}
	}
	h.Unordered = true
	check(t, h, want...)
}

func testMutation(t *testing.T, h Harness) {
	t.Helper()
	ev := Full()
	want := Full()
	write(t, h, ev)
	ev.Details["field"] = "changed"
	ev.Details["added"] = true
	delete(ev.Details, "count")
	check(t, h, want)
}

// fakeQuerier records the calls a sink makes and fails them when err is
// set. Foundation tests may not import a SQL driver, so it stands in for a
// transaction.
var (
	errNoRows  = errors.New("audittest: fake querier has no rows")
	errQuerier = errors.New("audittest: fake querier failure")
)

type fakeQuerier struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (f *fakeQuerier) hit() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.err
}

func (f *fakeQuerier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// ExecContext records the call and returns the configured error.
func (f *fakeQuerier) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	if err := f.hit(); err != nil {
		return nil, err
	}
	return driver.RowsAffected(1), nil
}

// QueryContext records the call and returns the configured error.
func (f *fakeQuerier) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	if err := f.hit(); err != nil {
		return nil, err
	}
	return nil, errNoRows
}

// QueryRowContext records the call; it returns no row.
func (f *fakeQuerier) QueryRowContext(context.Context, string, ...any) *sql.Row {
	_ = f.hit()
	return nil
}

// testTx writes through WriteTx with a fake Querier. It does not roll
// anything back: real atomicity is for the sink author to prove against a
// database.
//
// testTx writes through WriteTx with a fake Querier. A sink without SQL
// ignores the querier and must then store the event; a SQL sink must use
// the querier it is given (the case cannot read back through a fake).
func testTx(t *testing.T, h Harness) {
	t.Helper()
	ts, ok := h.Sink.(audit.TxSink)
	if !ok {
		t.Skip("sink does not implement audit.TxSink")
	}
	q := &fakeQuerier{}
	want := Full()
	if err := ts.WriteTx(t.Context(), q, want); err != nil {
		t.Fatalf("WriteTx: %v", err)
	}
	if q.count() == 0 {
		check(t, h, want)
	}
}

// testTxError checks that a failure of the querier is returned, when the
// sink uses the querier at all.
func testTxError(t *testing.T, h Harness) {
	t.Helper()
	ts, ok := h.Sink.(audit.TxSink)
	if !ok {
		t.Skip("sink does not implement audit.TxSink")
	}
	q := &fakeQuerier{err: errQuerier}
	err := ts.WriteTx(t.Context(), q, Full())
	if q.count() > 0 && !errors.Is(err, errQuerier) {
		t.Errorf("WriteTx = %v, want an error wrapping the querier's", err)
	}
}

func write(t *testing.T, h Harness, e audit.Event) {
	t.Helper()
	if err := h.Sink.Write(t.Context(), e); err != nil {
		t.Fatalf("Write(%s): %v", e.ID, err)
	}
}

// check reads the sink's events and compares them with want.
func check(t *testing.T, h Harness, want ...audit.Event) {
	t.Helper()
	got, err := h.Events(t.Context())
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("Events returned %d events, want %d", len(got), len(want))
	}
	byID := make(map[string]int, len(got))
	for i := range got {
		byID[got[i].ID] = i
	}
	for i := range want {
		j := i
		if h.Unordered {
			var ok bool
			if j, ok = byID[want[i].ID]; !ok {
				t.Errorf("event %s was not stored", want[i].ID)
				continue
			}
		}
		g, w := canonical(t, got[j], h.TimePrecision), canonical(t, want[i], h.TimePrecision)
		if g != w {
			t.Errorf("event %d read back as\n%s\nwant\n%s", i, g, w)
		}
	}
}

// canonical returns e's JSON form with the time truncated and in UTC and
// empty details dropped; encoding/json sorts map keys, so equal events give
// equal strings.
func canonical(t *testing.T, e audit.Event, precision time.Duration) string {
	t.Helper()
	if precision > 0 {
		e.Time = e.Time.Truncate(precision)
	}
	e.Time = e.Time.UTC()
	if len(e.Details) == 0 {
		e.Details = nil
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("encode event %s: %v", e.ID, err)
	}
	return string(b)
}
