package wsserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/redact"
)

const (
	ticketPrefix  = "ticket."
	ticketBytes   = 32
	defaultTTL    = 30 * time.Second
	minTicketTTL  = time.Second
	maxTicketTTL  = 5 * time.Minute
	ticketEncoded = 43 // base64url length of ticketBytes, unpadded
)

// Subject is what a ticket is bound to and who a connection acts for. All
// three fields are required.
type Subject struct {
	// UserID is the signed-in user.
	UserID string
	// SessionID is the public ID of the browser session, never its token. A
	// caller that signed in with an API token has none and is refused.
	SessionID string
	// Resource names what the socket gives access to, such as
	// "terminal:42". The application must authorize it both when it issues
	// the ticket and when it accepts the socket.
	Resource string
}

func (s Subject) valid() bool {
	return s.UserID != "" && s.SessionID != "" && s.Resource != ""
}

// digest hashes the fields with their lengths, so that no two subjects share
// an input.
func (s Subject) digest() [sha256.Size]byte {
	var b []byte
	for _, f := range []string{s.UserID, s.SessionID, s.Resource} {
		b = binary.AppendUvarint(b, uint64(len(f)))
		b = append(b, f...)
	}
	return sha256.Sum256(b)
}

// Ticket is a single-use admission to one WebSocket.
type Ticket struct {
	// Protocol is the value the page passes to the WebSocket constructor as
	// an extra subprotocol: "ticket." and 43 base64url characters. It prints
	// and encodes as [REDACTED]; call Reveal to put it in the response.
	Protocol redact.Secret[string]
	// ExpiresAt is when the ticket stops being accepted.
	ExpiresAt time.Time
}

// Tickets issues and redeems tickets. Create it with NewTickets; the zero
// value is not usable. Safe for concurrent use.
type Tickets struct {
	ttl   time.Duration
	store TicketStore
	now   func() time.Time
	rand  io.Reader
}

type ticketConfig struct {
	ttl   time.Duration
	store TicketStore
	now   func() time.Time
	rand  io.Reader
}

// TicketOption configures NewTickets.
type TicketOption func(*ticketConfig) error

// WithTicketTTL sets how long a ticket is valid. Default 30 seconds;
// 1 second to 5 minutes.
func WithTicketTTL(d time.Duration) TicketOption {
	return func(c *ticketConfig) error {
		if d < minTicketTTL || d > maxTicketTTL {
			return fmt.Errorf("%w: ticket TTL %s is not between %s and %s", ErrInvalidOption, d, minTicketTTL, maxTicketTTL)
		}
		c.ttl = d
		return nil
	}
}

// WithTicketStore replaces the in-memory store, for several processes.
func WithTicketStore(s TicketStore) TicketOption {
	return func(c *ticketConfig) error {
		if s == nil {
			return fmt.Errorf("%w: nil ticket store", ErrInvalidOption)
		}
		c.store = s
		return nil
	}
}

// WithTicketClock sets the source of the current time. Default time.Now. A
// store given with WithTicketStore keeps its own clock.
func WithTicketClock(now func() time.Time) TicketOption {
	return func(c *ticketConfig) error {
		if now == nil {
			return fmt.Errorf("%w: nil ticket clock", ErrInvalidOption)
		}
		c.now = now
		return nil
	}
}

// WithRand sets the random source. Default crypto/rand.Reader. A source
// other than a cryptographic one is for tests only. It must be safe for
// concurrent use.
func WithRand(r io.Reader) TicketOption {
	return func(c *ticketConfig) error {
		if r == nil {
			return fmt.Errorf("%w: nil random source", ErrInvalidOption)
		}
		c.rand = r
		return nil
	}
}

// NewTickets returns a Tickets that keeps tickets in memory for 30 seconds.
// It returns an error wrapping ErrInvalidOption for a bad option.
func NewTickets(opts ...TicketOption) (*Tickets, error) {
	c := ticketConfig{ttl: defaultTTL, now: time.Now, rand: rand.Reader}
	for _, o := range opts {
		if o == nil {
			return nil, fmt.Errorf("%w: nil option", ErrInvalidOption)
		}
		if err := o(&c); err != nil {
			return nil, err
		}
	}
	if c.store == nil {
		c.store = NewMemoryTicketStore(c.now)
	}
	return &Tickets{ttl: c.ttl, store: c.store, now: c.now, rand: c.rand}, nil
}

// Issue creates a ticket for s. Serve it from a route that checks the
// session, the origin and the CSRF token, and send "Cache-Control: no-store".
// It returns ErrInvalidSubject when a field of s is empty, ErrTooManyTickets
// (wrapped) when the store is full, and random source and store errors
// wrapped.
func (t *Tickets) Issue(ctx context.Context, s Subject) (Ticket, error) {
	if !s.valid() {
		return Ticket{}, ErrInvalidSubject
	}
	var raw [ticketBytes]byte
	if _, err := io.ReadFull(t.rand, raw[:]); err != nil {
		return Ticket{}, fmt.Errorf("wsserver: read random source: %w", err)
	}
	protocol := ticketPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	expires := t.now().Add(t.ttl)
	rec := TicketRecord{Digest: sha256.Sum256([]byte(protocol)), Subject: s, ExpiresAt: expires}
	if err := t.store.Put(ctx, rec); err != nil {
		return Ticket{}, fmt.Errorf("wsserver: store ticket: %w", err)
	}
	return Ticket{Protocol: redact.NewSecret(protocol), ExpiresAt: expires}, nil
}

// Redeem uses up the ticket and checks that it belongs to s. Server.Accept
// calls it; call it yourself only for another transport. Any refusal is
// ErrTicketRefused, whatever the cause: malformed, unknown, used, expired or
// issued for another subject. A ticket presented for the wrong subject is
// used up too. Store errors are returned wrapped.
func (t *Tickets) Redeem(ctx context.Context, protocol string, s Subject) error {
	if !wellFormed(protocol) {
		return ErrTicketRefused
	}
	rec, err := t.store.Take(ctx, sha256.Sum256([]byte(protocol)))
	switch {
	case errors.Is(err, ErrTicketNotFound):
		return ErrTicketRefused
	case err != nil:
		return fmt.Errorf("wsserver: take ticket: %w", err)
	}
	want, got := rec.Subject.digest(), s.digest()
	if subtle.ConstantTimeCompare(want[:], got[:]) != 1 || !t.now().Before(rec.ExpiresAt) {
		return ErrTicketRefused
	}
	return nil
}

// wellFormed reports whether protocol has the exact shape of a ticket.
func wellFormed(protocol string) bool {
	enc, ok := strings.CutPrefix(protocol, ticketPrefix)
	if !ok || len(enc) != ticketEncoded {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(enc)
	return err == nil && len(raw) == ticketBytes
}
