package auditchain

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Filter selects events for [Store.Query]. The zero Filter selects every
// event, oldest first. Every set field must match.
type Filter struct {
	// AfterSeq selects events with a sequence number above it, for paging.
	AfterSeq int64
	// Since selects events at or after this time; the zero time is no bound.
	Since time.Time
	// Until selects events before this time; the zero time is no bound.
	Until time.Time
	// Action selects one action, such as "user.login".
	Action string
	// ActionPrefix selects the actions that start with this text, such as
	// "user.". It is compared byte for byte: case matters, and "%" and "_"
	// are ordinary characters. When Action is set too, both must match.
	ActionPrefix string
	// Via selects events that arrived through this channel: the exact value
	// of the event's Meta.Via, such as "http". Actor.Via is not considered.
	Via string
	// Outcome selects one outcome.
	Outcome audit.Outcome
	// ActorID selects events by this actor's ID.
	ActorID string
	// TargetKind and TargetID select events about this target. Either may
	// be set alone.
	TargetKind, TargetID string
	// Limit caps the number of events returned. 0 or less means
	// [DefaultQueryLimit]; values above [MaxQueryLimit] are lowered to it.
	// Page through more with AfterSeq.
	Limit int
	// Newest returns the newest events first instead of the oldest.
	Newest bool
}

const (
	// DefaultQueryLimit is how many events [Store.Query] returns when
	// [Filter.Limit] is not set.
	DefaultQueryLimit = 1000
	// MaxQueryLimit is the most events one [Store.Query] returns.
	MaxQueryLimit = 10000
)

// Record is an event as stored, with its place in the chain.
type Record struct {
	// Seq is the sequence number in the chain, from 1.
	Seq int64
	// Event is the stored event. Its Time has millisecond precision. Details
	// are nil when the event has none, or when they are sealed and the Store
	// has no sealer (see Sealed). Numbers in Details are float64, which
	// rounds integers above 2^53, unless the Store has [WithUseNumber].
	Event audit.Event
	// Sealed is true when the event's details are stored sealed.
	Sealed bool
	// Hash is the chain hash of the event.
	Hash []byte
	// Err is set when this event's details could not be opened or decoded
	// (wrong or lost key, a row copied from elsewhere); Event then has no
	// details. The other records of the same Query are unaffected.
	Err error
}

// Query returns the events selected by f, oldest first unless
// [Filter.Newest]. With a sealer ([WithSealer]) sealed details are opened;
// without one they are left out and Record.Sealed is true, so a Store
// without the key can list who did what but not read the details. It
// sets Record.Err, and still returns the other records, when a sealed detail
// cannot be opened (wrong or lost key version, or a row copied from another
// place); Err wraps the sealer's error. At most [Filter.Limit] events
// ([DefaultQueryLimit] when unset, never more than [MaxQueryLimit]) are
// returned: page with [Filter.AfterSeq]. Query does not verify the chain:
// call [Store.Verify].
func (s *Store) Query(ctx context.Context, f Filter) ([]Record, error) {
	var (
		where []string
		args  []any
	)
	add := func(cond string, v any) {
		where = append(where, cond)
		args = append(args, v)
	}
	if f.AfterSeq > 0 {
		add("seq > ?", f.AfterSeq)
	}
	if !f.Since.IsZero() {
		add("at >= ?", sqlitedb.Millis(f.Since))
	}
	if !f.Until.IsZero() {
		add("at < ?", sqlitedb.Millis(f.Until))
	}
	if f.Action != "" {
		add("action = ?", f.Action)
	}
	if f.ActionPrefix != "" {
		add("action >= ?", f.ActionPrefix)
		if end, ok := prefixEnd(f.ActionPrefix); ok {
			add("action < ?", end)
		}
	}
	if f.Via != "" {
		add("via = ?", f.Via)
	}
	if f.Outcome != "" {
		add("outcome = ?", string(f.Outcome))
	}
	if f.ActorID != "" {
		add("actor_id = ?", f.ActorID)
	}
	if f.TargetKind != "" {
		add("target_kind = ?", f.TargetKind)
	}
	if f.TargetID != "" {
		add("target_id = ?", f.TargetID)
	}
	query := "SELECT " + columns + " FROM " + s.tables.Events
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	if f.Newest {
		query += " ORDER BY seq DESC"
	} else {
		query += " ORDER BY seq"
	}
	limit := f.Limit
	if limit <= 0 {
		limit = s.defQuery
	}
	query += " LIMIT ?"
	args = append(args, min(limit, s.maxQuery))
	out, _, err := s.scan(ctx, "auditchain.query", query, args)
	return out, err
}

// prefixEnd returns the smallest string above every string that starts with p,
// so that "s >= p AND s < end" selects the prefix under SQLite's byte-wise
// BINARY collation. A range needs no escaping and can use an index, unlike
// LIKE, which also ignores ASCII case. ok is false when there is no such bound
// (p is empty or all 0xff bytes).
func prefixEnd(p string) (end string, ok bool) {
	b := []byte(p)
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] < 0xff {
			b[i]++
			return string(b[:i+1]), true
		}
	}
	return "", false
}

// scan runs a SELECT of [columns] and returns its records and raw rows.
func (s *Store) scan(ctx context.Context, name, query string, args []any) ([]Record, []row, error) {
	var (
		out  []Record
		raws []row
	)
	err := s.db.ReadTx(ctx, name, func(tx *sqlitedb.Tx) error {
		out, raws = nil, nil // ReadTx runs fn again on SQLITE_BUSY
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("auditchain: query events: %w", err)
		}
		defer rows.Close() //nolint:errcheck // read-only cursor
		for rows.Next() {
			var r row
			if err := rows.Scan(r.dest()...); err != nil {
				return fmt.Errorf("auditchain: query events: %w", err)
			}
			rec, err := s.record(&r)
			if err != nil {
				return err
			}
			out = append(out, rec)
			raws = append(raws, r)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("auditchain: query events: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return out, raws, nil
}

func (s *Store) record(r *row) (Record, error) {
	e, err := r.event()
	if err != nil {
		return Record{}, err
	}
	rec := Record{Seq: r.seq, Sealed: len(r.sealed) > 0, Hash: r.hash}
	rec.Event = e
	doc := []byte(r.details)
	if rec.Sealed {
		doc = nil
		if s.sealer != nil {
			if doc, err = s.sealer.Open(detailsAAD(r.id, r.seq), r.sealed); err != nil {
				rec.Err = fmt.Errorf("auditchain: open details of event %d: %w", r.seq, err)
				return rec, nil
			}
		}
	}
	if doc != nil {
		if err := decodeDetails(&e, doc, s.useNumber); err != nil {
			rec.Err = fmt.Errorf("auditchain: decode details of event %d: %w", r.seq, err)
			return rec, nil
		}
	}
	rec.Event = e
	return rec, nil
}
