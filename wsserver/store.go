package wsserver

import (
	"context"
	"slices"
	"sync"
	"time"
)

const (
	maxTickets           = 10_000
	maxTicketsPerSession = 16
)

// TicketRecord is what a store keeps. It holds no secret.
type TicketRecord struct {
	// Digest is the SHA-256 digest of the ticket.
	Digest    [32]byte
	Subject   Subject
	ExpiresAt time.Time
}

// TicketStore keeps issued tickets. Implementations must be safe for
// concurrent use. wsservertest.Run checks one.
type TicketStore interface {
	// Put stores r. It returns ErrTooManyTickets when the store is full.
	Put(ctx context.Context, r TicketRecord) error
	// Take deletes the record with the digest and returns it, in one atomic
	// step: of several concurrent calls exactly one gets the record, also
	// across processes. The others get ErrTicketNotFound. It returns expired
	// records as they are; Tickets checks the expiry.
	Take(ctx context.Context, digest [32]byte) (TicketRecord, error)
}

type sessionKey struct{ user, session string }

// MemoryTicketStore is the default store, for one process. Create it with
// NewMemoryTicketStore; the zero value is not usable. Safe for concurrent
// use.
type MemoryTicketStore struct {
	now func() time.Time

	mu      sync.Mutex
	records map[[32]byte]TicketRecord
	// sessions lists each session's digests, oldest first.
	sessions map[sessionKey][][32]byte
}

// NewMemoryTicketStore returns a store of at most 10,000 tickets, 16 of them
// per session. A session's 17th ticket replaces its oldest one. When the
// store is full it drops expired tickets, and returns ErrTooManyTickets if
// none had expired. now is the time source; nil means time.Now.
func NewMemoryTicketStore(now func() time.Time) *MemoryTicketStore {
	if now == nil {
		now = time.Now
	}
	return &MemoryTicketStore{
		now:      now,
		records:  map[[32]byte]TicketRecord{},
		sessions: map[sessionKey][][32]byte{},
	}
}

// Put stores r. It returns ErrTooManyTickets when the store is full of
// tickets that have not expired. It ignores ctx: it never blocks.
func (m *MemoryTicketStore) Put(_ context.Context, r TicketRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.remove(r.Digest)
	key := sessionKey{r.Subject.UserID, r.Subject.SessionID}
	if l := m.sessions[key]; len(l) >= maxTicketsPerSession {
		m.remove(l[0])
	}
	if len(m.records) >= maxTickets {
		now := m.now()
		for d, old := range m.records {
			if !now.Before(old.ExpiresAt) {
				m.remove(d)
			}
		}
		if len(m.records) >= maxTickets {
			return ErrTooManyTickets
		}
	}
	m.records[r.Digest] = r
	m.sessions[key] = append(m.sessions[key], r.Digest)
	return nil
}

// Take deletes and returns the record with the digest, or returns
// ErrTicketNotFound. It ignores ctx: it never blocks.
func (m *MemoryTicketStore) Take(_ context.Context, digest [32]byte) (TicketRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.remove(digest)
	if !ok {
		return TicketRecord{}, ErrTicketNotFound
	}
	return r, nil
}

// remove deletes a record. m.mu must be held.
func (m *MemoryTicketStore) remove(digest [32]byte) (TicketRecord, bool) {
	r, ok := m.records[digest]
	if !ok {
		return TicketRecord{}, false
	}
	delete(m.records, digest)
	key := sessionKey{r.Subject.UserID, r.Subject.SessionID}
	l := slices.DeleteFunc(m.sessions[key], func(d [32]byte) bool { return d == digest })
	if len(l) == 0 {
		delete(m.sessions, key)
	} else {
		m.sessions[key] = l
	}
	return r, true
}
