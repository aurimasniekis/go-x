package auditchain_test

import (
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// fullEvent returns an event with every field set.
func fullEvent() audit.Event {
	return audit.Event{
		ID: "evt_full", Time: epoch.Add(123456789 * time.Nanosecond), Action: "thing.change",
		Outcome: audit.OutcomeSuccess, Reason: "reason",
		Actor:  audit.Actor{Kind: audit.KindUser, ID: "u1", Name: "alice", Via: "oauth", Run: "run", Channel: "ops"},
		Target: audit.Target{Kind: "thing", ID: "t1", Name: "one"},
		Meta:   audit.Meta{RequestID: "r1", CorrelationID: "c1", IP: netip.MustParseAddr("192.0.2.1"), UserAgent: "ua", Via: "http"},
		Details: map[string]any{
			"n": 3, "f": 1.5, "big": int64(1) << 53, "html": "<a&b>", "list": []any{1, "x", nil, true}, "empty": []any{},
			"nested": struct {
				Z string `json:"z"`
				A int    `json:"a"`
			}{"a/b", 1},
		},
	}
}

// jsonRoundTrip returns e as a receiver of its JSON would see it.
func jsonRoundTrip(t *testing.T, e audit.Event) audit.Event {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var out audit.Event
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// stores are the two ways details are stored.
func stores(t *testing.T) map[string][]auditchain.Option {
	t.Helper()
	return map[string][]auditchain.Option{"plain": nil, "sealed": {auditchain.WithSealer(newKeyring(t))}}
}

func TestResentEventIsDuplicate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		resend func(t *testing.T, e audit.Event) audit.Event
	}{
		{"unchanged", func(_ *testing.T, e audit.Event) audit.Event { return e }},
		{"JSON round trip", jsonRoundTrip},
		{"other time zone", func(_ *testing.T, e audit.Event) audit.Event {
			e.Time = e.Time.In(time.FixedZone("x", 3*3600))
			return e
		}},
		{"millisecond precision", func(_ *testing.T, e audit.Event) audit.Event {
			e.Time = e.Time.Truncate(time.Millisecond)
			return e
		}},
		{"raw details value", func(_ *testing.T, e audit.Event) audit.Event {
			e.Details["nested"] = json.RawMessage(`{ "a": 1, "z": "a\/b" }`)
			return e
		}},
	}
	for name, opts := range stores(t) {
		for _, tt := range tests {
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				t.Parallel()
				s, _ := newStore(t, opts...)
				// An earlier event, so that the sequence number is not 1.
				if err := s.Write(t.Context(), event(0)); err != nil {
					t.Fatal(err)
				}
				if err := s.Write(t.Context(), fullEvent()); err != nil {
					t.Fatal(err)
				}
				wantDuplicate(t, s.Write(t.Context(), tt.resend(t, fullEvent())))
			})
		}
	}
}

func TestOtherContentIsReused(t *testing.T) {
	t.Parallel()
	tests := map[string]func(e *audit.Event){
		"time":            func(e *audit.Event) { e.Time = e.Time.Add(time.Millisecond) },
		"no time":         func(e *audit.Event) { e.Time = time.Time{} },
		"action":          func(e *audit.Event) { e.Action = "thing.delete" },
		"outcome":         func(e *audit.Event) { e.Outcome = audit.OutcomeFailure },
		"reason":          func(e *audit.Event) { e.Reason = "" },
		"actor kind":      func(e *audit.Event) { e.Actor.Kind = audit.KindService },
		"actor id":        func(e *audit.Event) { e.Actor.ID = "u2" },
		"actor name":      func(e *audit.Event) { e.Actor.Name = "Alice" },
		"actor via":       func(e *audit.Event) { e.Actor.Via = "" },
		"actor run":       func(e *audit.Event) { e.Actor.Run = "" },
		"actor channel":   func(e *audit.Event) { e.Actor.Channel = "" },
		"target kind":     func(e *audit.Event) { e.Target.Kind = "other" },
		"target id":       func(e *audit.Event) { e.Target.ID = "t2" },
		"target name":     func(e *audit.Event) { e.Target.Name = "" },
		"request id":      func(e *audit.Event) { e.Meta.RequestID = "r2" },
		"correlation id":  func(e *audit.Event) { e.Meta.CorrelationID = "" },
		"ip":              func(e *audit.Event) { e.Meta.IP = netip.MustParseAddr("::ffff:192.0.2.1") },
		"user agent":      func(e *audit.Event) { e.Meta.UserAgent = "" },
		"via":             func(e *audit.Event) { e.Meta.Via = "mcp" },
		"a detail":        func(e *audit.Event) { e.Details["n"] = 4 },
		"an added detail": func(e *audit.Event) { e.Details["more"] = nil },
		"a string number": func(e *audit.Event) { e.Details["n"] = "3" },
		"number text":     func(e *audit.Event) { e.Details["n"] = json.Number("3.0") },
		"large integer":   func(e *audit.Event) { e.Details["big"] = int64(1)<<53 + 1 },
		"list order":      func(e *audit.Event) { e.Details["list"] = []any{"x", 1, nil, true} },
		"empty list":      func(e *audit.Event) { e.Details["empty"] = nil },
		"repeated key":    func(e *audit.Event) { e.Details["nested"] = json.RawMessage(`{"a":2,"a":1,"z":"a/b"}`) },
		"no details":      func(e *audit.Event) { e.Details = nil },
	}
	for name, opts := range stores(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := newStore(t, opts...)
			if err := s.Write(t.Context(), fullEvent()); err != nil {
				t.Fatal(err)
			}
			for field, change := range tests {
				t.Run(field, func(t *testing.T) {
					t.Parallel()
					e := fullEvent()
					change(&e)
					wantReused(t, s.Write(t.Context(), e))
				})
			}
		})
	}
}

func TestEventWithoutDetails(t *testing.T) {
	t.Parallel()
	for name, opts := range stores(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := newStore(t, opts...)
			e := event(0)
			e.Details = nil
			if err := s.Write(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			e.Details = map[string]any{}
			wantDuplicate(t, s.Write(t.Context(), e))
			e.Details = map[string]any{"n": 1}
			wantReused(t, s.Write(t.Context(), e))
		})
	}
}

func TestReusedErrorHoldsNoContent(t *testing.T) {
	t.Parallel()
	for name, opts := range stores(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := newStore(t, opts...)
			if err := s.Write(t.Context(), event(0)); err != nil {
				t.Fatal(err)
			}
			e := event(0)
			e.Reason = "private-reason"
			e.Details = map[string]any{"secret": "private-detail"}
			err := s.Write(t.Context(), e)
			wantReused(t, err)
			for _, content := range []string{"private", "hunter2", "thing.change", "u1", e.ID} {
				if strings.Contains(err.Error(), content) {
					t.Fatalf("error %q holds %q", err, content)
				}
			}
		})
	}
}

// When the sealed details cannot be opened, neither answer is given.
func TestSealedDetailsCannotBeCompared(t *testing.T) {
	t.Parallel()
	tests := map[string][]auditchain.Option{
		"no sealer": nil,
		"other key": {auditchain.WithSealer(newKeyring(t))},
	}
	for name, opts := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			writer, db := newStore(t, auditchain.WithSealer(newKeyring(t)))
			if err := writer.Write(t.Context(), event(0)); err != nil {
				t.Fatal(err)
			}
			s, err := auditchain.New(t.Context(), db, opts...)
			if err != nil {
				t.Fatal(err)
			}
			wantOtherConstraint(t, s.Write(t.Context(), event(0)))
			// A difference outside the details needs no key.
			other := event(0)
			other.Reason = "other"
			wantReused(t, s.Write(t.Context(), other))
		})
	}
}

// One transaction holds an event, another one under its ID and the event
// again.
func TestReusedInOneTransaction(t *testing.T) {
	t.Parallel()
	for name, opts := range stores(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, db := newStore(t, opts...)
			err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
				if _, err := s.Append(t.Context(), tx, event(0)); err != nil {
					return err
				}
				other := event(1)
				other.ID = event(0).ID
				_, err := s.Append(t.Context(), tx, other)
				wantReused(t, err)
				_, err = s.Append(t.Context(), tx, event(0))
				wantDuplicate(t, err)
				_, err = s.Append(t.Context(), tx, event(1))
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if res := verify(t, s); !res.OK || res.Events != 2 {
				t.Fatalf("Verify = %+v", res)
			}
		})
	}
}

// Writers adding one ID at once: one wins, those with its content get
// ErrDuplicate and the others ErrIDReused.
func TestParallelWritersOneID(t *testing.T) {
	t.Parallel()
	const writers = 8
	s, _ := newStore(t)
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			e := event(i % 2)
			e.ID = "evt_shared"
			errs[i] = s.Write(t.Context(), e)
		})
	}
	wg.Wait()
	winner := -1
	for i, err := range errs {
		if err == nil {
			if winner >= 0 {
				t.Fatalf("writers %d and %d both stored the ID", winner, i)
			}
			winner = i
		}
	}
	if winner < 0 {
		t.Fatalf("no writer stored the event: %v", errors.Join(errs...))
	}
	for i, err := range errs {
		switch {
		case i == winner:
		case i%2 == winner%2:
			wantDuplicate(t, err)
		default:
			wantReused(t, err)
		}
	}
}

// The limits the recording guide states.
func TestResendLimits(t *testing.T) {
	t.Parallel()
	t.Run("repeated key, same bytes", func(t *testing.T) {
		t.Parallel()
		s, _ := newStore(t)
		e := event(0)
		e.Details = map[string]any{"raw": json.RawMessage(`{"a":1,"a":2}`)}
		if err := s.Write(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		wantDuplicate(t, s.Write(t.Context(), e))
	})
	t.Run("invalid UTF-8 after a JSON round trip", func(t *testing.T) {
		t.Parallel()
		s, _ := newStore(t)
		e := event(0)
		e.Reason = "a\xffb"
		if err := s.Write(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		wantDuplicate(t, s.Write(t.Context(), e))
		wantReused(t, s.Write(t.Context(), jsonRoundTrip(t, e)))
	})
	t.Run("Recorder with another context", func(t *testing.T) {
		t.Parallel()
		s, _ := newStore(t)
		rec := audit.New(s)
		e := event(0)
		if err := rec.Record(audit.WithMeta(t.Context(), audit.Meta{RequestID: "r1"}), e); err != nil {
			t.Fatal(err)
		}
		wantReused(t, rec.Record(audit.WithMeta(t.Context(), audit.Meta{RequestID: "r2"}), e))
	})
}

func FuzzResentEvent(f *testing.F) {
	f.Add("reason", "name", "value", int64(0))
	f.Add("a\x00b", "<&>", string(rune(0x2028)), int64(-1))
	f.Add("\xff", "'", "\xff", int64(1<<62))
	f.Fuzz(func(t *testing.T, reason, name, value string, n int64) {
		s, _ := newStore(t)
		e := event(0)
		e.Reason, e.Actor.Name = reason, name
		e.Details = map[string]any{value: value, "n": n}
		if err := s.Write(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		wantDuplicate(t, s.Write(t.Context(), e))
		e.Reason = reason + "x"
		wantReused(t, s.Write(t.Context(), e))
	})
}

func BenchmarkWriteReused(b *testing.B) {
	db := sqlitetest.Open(b)
	s, err := auditchain.New(b.Context(), db)
	if err != nil {
		b.Fatal(err)
	}
	e := audit.Event{ID: "evt_1", Action: "a.b", Time: epoch, Details: map[string]any{"n": 1}}
	if err := s.Write(b.Context(), e); err != nil {
		b.Fatal(err)
	}
	e.Details = map[string]any{"n": 2}
	for b.Loop() {
		if err := s.Write(b.Context(), e); !errors.Is(err, auditchain.ErrIDReused) {
			b.Fatal(err)
		}
	}
}
