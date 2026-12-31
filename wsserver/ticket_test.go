package wsserver_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/aurimasniekis/go-x/wsserver"
	"github.com/aurimasniekis/go-x/wsserver/wsservertest"
)

func newTickets(t *testing.T, opts ...wsserver.TicketOption) *wsserver.Tickets {
	t.Helper()
	tickets, err := wsserver.NewTickets(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return tickets
}

func issue(t *testing.T, tickets *wsserver.Tickets, s wsserver.Subject) string {
	t.Helper()
	tk, err := tickets.Issue(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	return tk.Protocol.Reveal()
}

func TestMemoryTicketStore(t *testing.T) {
	t.Parallel()
	wsservertest.Run(t, func(*testing.T) wsserver.TicketStore { return wsserver.NewMemoryTicketStore(nil) })
}

func TestTickets(t *testing.T) {
	t.Parallel()
	tickets := newTickets(t)
	p := issue(t, tickets, subject())
	if !strings.HasPrefix(p, "ticket.") || len(p) != len("ticket.")+43 {
		t.Fatalf("ticket of %d bytes", len(p))
	}
	if err := tickets.Redeem(t.Context(), p, subject()); err != nil {
		t.Fatal(err)
	}
	if err := tickets.Redeem(t.Context(), p, subject()); !errors.Is(err, wsserver.ErrTicketRefused) {
		t.Fatalf("second Redeem = %v", err)
	}
}

// A ticket tried for another subject is refused and used up.
func TestTicketBinding(t *testing.T) {
	t.Parallel()
	base := subject()
	for name, other := range map[string]wsserver.Subject{
		"user":           {UserID: "bob", SessionID: base.SessionID, Resource: base.Resource},
		"session":        {UserID: base.UserID, SessionID: "ses_2", Resource: base.Resource},
		"resource":       {UserID: base.UserID, SessionID: base.SessionID, Resource: "terminal:43"},
		"field boundary": {UserID: base.UserID + "s", SessionID: base.SessionID[1:], Resource: base.Resource},
		"empty":          {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tickets := newTickets(t)
			p := issue(t, tickets, base)
			for _, s := range []wsserver.Subject{other, base} {
				if err := tickets.Redeem(t.Context(), p, s); !errors.Is(err, wsserver.ErrTicketRefused) {
					t.Fatalf("Redeem(%+v) = %v", s, err)
				}
			}
		})
	}
}

func TestTicketExpiry(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		after time.Duration
		ok    bool
	}{
		"just before": {time.Minute - time.Nanosecond, true},
		"at":          {time.Minute, false},
		"after":       {time.Minute + time.Nanosecond, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
			tickets := newTickets(t, wsserver.WithTicketTTL(time.Minute),
				wsserver.WithTicketClock(func() time.Time { return now }))
			tk, err := tickets.Issue(t.Context(), subject())
			if err != nil {
				t.Fatal(err)
			}
			if !tk.ExpiresAt.Equal(now.Add(time.Minute)) {
				t.Errorf("ExpiresAt = %v", tk.ExpiresAt)
			}
			now = now.Add(tc.after)
			err = tickets.Redeem(t.Context(), tk.Protocol.Reveal(), subject())
			if (err == nil) != tc.ok {
				t.Errorf("Redeem = %v", err)
			}
		})
	}
}

func TestTicketMalformed(t *testing.T) {
	t.Parallel()
	tickets := newTickets(t)
	p := issue(t, tickets, subject())
	enc := strings.TrimPrefix(p, "ticket.")
	for name, bad := range map[string]string{
		"empty":            "",
		"no prefix":        enc,
		"upper prefix":     "TICKET." + enc,
		"short":            p[:len(p)-1],
		"long":             p + "A",
		"padding":          p[:len(p)-1] + "=",
		"not base64url":    p[:len(p)-1] + "+",
		"non-zero padding": "ticket." + strings.Repeat("A", 42) + "B",
	} {
		if err := tickets.Redeem(t.Context(), bad, subject()); !errors.Is(err, wsserver.ErrTicketRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := tickets.Redeem(t.Context(), p, subject()); err != nil {
		t.Errorf("the real ticket: %v", err)
	}
}

// recordingStore keeps what it was given and can fail.
type recordingStore struct {
	wsserver.TicketStore

	mu   sync.Mutex
	put  []wsserver.TicketRecord
	fail error
}

func (s *recordingStore) Put(ctx context.Context, r wsserver.TicketRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return s.fail
	}
	s.put = append(s.put, r)
	return s.TicketStore.Put(ctx, r)
}

func (s *recordingStore) Take(ctx context.Context, d [32]byte) (wsserver.TicketRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return wsserver.TicketRecord{}, s.fail
	}
	return s.TicketStore.Take(ctx, d)
}

func TestTicketStoreAndErrors(t *testing.T) {
	t.Parallel()
	store := &recordingStore{TicketStore: wsserver.NewMemoryTicketStore(nil)}
	tickets := newTickets(t, wsserver.WithTicketStore(store))
	p := issue(t, tickets, subject())
	if got := store.put[0]; got.Digest != sha256.Sum256([]byte(p)) || strings.Contains(fmt.Sprintf("%+v", got), p) {
		t.Errorf("the store got %+v", got)
	}

	broken := errors.New("store down")
	store.fail = broken
	if _, err := tickets.Issue(t.Context(), subject()); !errors.Is(err, broken) {
		t.Errorf("Issue = %v", err)
	}
	if err := tickets.Redeem(t.Context(), p, subject()); !errors.Is(err, broken) || errors.Is(err, wsserver.ErrTicketRefused) {
		t.Errorf("Redeem = %v", err)
	}

	noRand := newTickets(t, wsserver.WithRand(iotest.ErrReader(io.ErrUnexpectedEOF)))
	if _, err := noRand.Issue(t.Context(), subject()); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("Issue without randomness = %v", err)
	}
	fixed := newTickets(t, wsserver.WithRand(bytes.NewReader(make([]byte, 32))))
	if got := issue(t, fixed, subject()); got != "ticket."+strings.Repeat("A", 43) {
		t.Errorf("ticket from zeros = %q", got)
	}

	for name, s := range map[string]wsserver.Subject{
		"user":     {SessionID: "s", Resource: "r"},
		"session":  {UserID: "u", Resource: "r"},
		"resource": {UserID: "u", SessionID: "s"},
	} {
		if _, err := tickets.Issue(t.Context(), s); !errors.Is(err, wsserver.ErrInvalidSubject) {
			t.Errorf("empty %s: %v", name, err)
		}
	}
}

func TestTicketOptions(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]wsserver.TicketOption{
		"nil":       nil,
		"short TTL": wsserver.WithTicketTTL(time.Second - 1),
		"long TTL":  wsserver.WithTicketTTL(5*time.Minute + 1),
		"store":     wsserver.WithTicketStore(nil),
		"clock":     wsserver.WithTicketClock(nil),
		"rand":      wsserver.WithRand(nil),
	} {
		if _, err := wsserver.NewTickets(o); !errors.Is(err, wsserver.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTicketIsRedacted(t *testing.T) {
	t.Parallel()
	tk, err := newTickets(t).Issue(t.Context(), subject())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "%v %+v %#v %s", tk, tk, tk, tk.Protocol)
	slog.New(slog.NewTextHandler(&out, nil)).Info("t", "ticket", tk, "protocol", tk.Protocol)
	slog.New(slog.NewJSONHandler(&out, nil)).Info("t", "ticket", tk)
	b, err := json.Marshal(tk)
	if err != nil {
		t.Fatal(err)
	}
	out.Write(b)
	if secret := strings.TrimPrefix(tk.Protocol.Reveal(), "ticket."); strings.Contains(out.String(), secret) {
		t.Errorf("the ticket is printed: %s", out.String())
	}
}

func TestParallelRedeem(t *testing.T) {
	t.Parallel()
	tickets := newTickets(t)
	p := issue(t, tickets, subject())
	errs := make(chan error, 32)
	for range cap(errs) {
		go func() { errs <- tickets.Redeem(t.Context(), p, subject()) }()
	}
	won := 0
	for range cap(errs) {
		if <-errs == nil {
			won++
		}
	}
	if won != 1 {
		t.Errorf("%d winners", won)
	}
}

func BenchmarkIssueRedeem(b *testing.B) {
	tickets, err := wsserver.NewTickets()
	if err != nil {
		b.Fatal(err)
	}
	ctx, s := b.Context(), subject()
	b.ReportAllocs()
	for b.Loop() {
		tk, err := tickets.Issue(ctx, s)
		if err != nil {
			b.Fatal(err)
		}
		if err := tickets.Redeem(ctx, tk.Protocol.Reveal(), s); err != nil {
			b.Fatal(err)
		}
	}
}

func TestMemoryTicketStoreLimits(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	m := wsserver.NewMemoryTicketStore(func() time.Time { return now })
	record := func(session, n int, ttl time.Duration) wsserver.TicketRecord {
		return wsserver.TicketRecord{
			Digest:    sha256.Sum256(fmt.Appendf(nil, "%d/%d", session, n)),
			Subject:   wsserver.Subject{UserID: "u", SessionID: strconv.Itoa(session), Resource: "r"},
			ExpiresAt: now.Add(ttl),
		}
	}
	put := func(r wsserver.TicketRecord) error { return m.Put(t.Context(), r) }
	has := func(r wsserver.TicketRecord) bool {
		t.Helper()
		_, err := m.Take(t.Context(), r.Digest)
		if err == nil {
			if err = put(r); err != nil {
				t.Fatal(err)
			}
			return true
		}
		return false
	}
	// Session 0 has one short-lived ticket; the rest fill the store.
	short := record(0, 0, time.Second)
	if err := put(short); err != nil {
		t.Fatal(err)
	}
	for n := range 10_000 - 1 {
		if err := put(record(1+n/16, n%16, time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := put(record(9999, 0, time.Hour)); !errors.Is(err, wsserver.ErrTooManyTickets) {
		t.Fatalf("Put into a full store = %v", err)
	}
	// A session at its limit still gets one: its oldest makes way, and the
	// others keep theirs.
	newest := record(1, 16, time.Hour)
	if err := put(newest); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Take(t.Context(), record(1, 0, 0).Digest); !errors.Is(err, wsserver.ErrTicketNotFound) {
		t.Errorf("the oldest of the session is kept: %v", err)
	}
	if err := put(newest); err != nil { // the same digest again
		t.Fatal(err)
	}
	if !has(record(2, 0, time.Hour)) || !has(short) {
		t.Error("another session lost a ticket")
	}
	// The store is still full.
	if err := put(record(9999, 0, time.Hour)); !errors.Is(err, wsserver.ErrTooManyTickets) {
		t.Fatalf("Put into a full store = %v", err)
	}
	now = now.Add(time.Second)
	if err := put(record(9999, 0, time.Hour)); err != nil {
		t.Fatalf("Put after an expiry = %v", err)
	}
	if has(short) {
		t.Error("the expired ticket is kept")
	}
}
