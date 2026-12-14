package auditchain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/ulid"
)

const schemaEvents = `CREATE TABLE IF NOT EXISTS auditchain_events (
	seq INTEGER PRIMARY KEY,
	id TEXT NOT NULL UNIQUE,
	at INTEGER NOT NULL,
	action TEXT NOT NULL,
	outcome TEXT NOT NULL,
	reason TEXT NOT NULL,
	actor_kind TEXT NOT NULL,
	actor_id TEXT NOT NULL,
	actor_name TEXT NOT NULL,
	actor_via TEXT NOT NULL,
	actor_run TEXT NOT NULL,
	actor_channel TEXT NOT NULL,
	target_kind TEXT NOT NULL,
	target_id TEXT NOT NULL,
	target_name TEXT NOT NULL,
	request_id TEXT NOT NULL,
	correlation_id TEXT NOT NULL,
	ip TEXT NOT NULL,
	user_agent TEXT NOT NULL,
	via TEXT NOT NULL,
	details TEXT NOT NULL,
	sealed BLOB NOT NULL,
	prev_hash BLOB NOT NULL,
	hash BLOB NOT NULL
)`

const schemaPrune = `CREATE TABLE IF NOT EXISTS auditchain_prune (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	through_seq INTEGER NOT NULL,
	through_hash BLOB NOT NULL,
	through_at INTEGER NOT NULL,
	pruned INTEGER NOT NULL
)`

// schemaIndexes returns the statements that create the query indexes.
func schemaIndexes() []string {
	return []string{
		"CREATE INDEX IF NOT EXISTS auditchain_events_at ON auditchain_events (at)",
		"CREATE INDEX IF NOT EXISTS auditchain_events_action ON auditchain_events (action, seq)",
		"CREATE INDEX IF NOT EXISTS auditchain_events_actor ON auditchain_events (actor_id, seq)",
		"CREATE INDEX IF NOT EXISTS auditchain_events_target ON auditchain_events (target_kind, target_id, seq)",
	}
}

// Store is a tamper-evident audit log in a SQLite database. Each event is
// a row that carries the SHA-256 hash of the row before it and its own
// hash, so editing, deleting or reordering stored events is found by
// [Store.Verify].
//
// A Store implements [audit.TxSink]: pass it to audit.New and call
// Recorder.RecordTx with the caller's transaction, or Recorder.Record for
// an event in a transaction of its own. Append, Write and WriteTx are safe
// for concurrent use: SQLite's single writer serializes the chain head
// when the transaction is a [sqlitedb.DB.Tx]. With another kind of
// transaction two writers may both read the same head; the second insert
// then fails: with SQLite's busy-snapshot error (satisfies
// [sqlitedb.IsBusy]) when the other transaction committed after this one
// began reading, or with a constraint error (satisfies
// [sqlitedb.IsConstraint]) on the duplicate sequence number. The chain never
// forks; the caller retries when either is true.
//
// A Store is safe for concurrent use. Create it with [New]; the zero value
// is not usable.
type Store struct {
	db     *sqlitedb.DB
	sealer Sealer
	now    func() time.Time
	ids    *ulid.Generator

	pruneBatch int64
	maxQuery   int
	defQuery   int // limit used when Filter.Limit is unset
}

var _ audit.TxSink = (*Store)(nil)

// New returns a Store over db and creates its tables (auditchain_events
// and auditchain_prune) when they do not exist.
//
// Defaults: no sealer (details are stored as JSON, see [WithSealer]) and
// the clock time.Now (see [WithClock]). New returns an error wrapping
// [ErrInvalidOption] for a nil db or a bad option, or the database's error
// when the tables cannot be created.
func New(ctx context.Context, db *sqlitedb.DB, opts ...Option) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	s := &Store{db: db, now: time.Now, pruneBatch: defaultPruneBatch, maxQuery: MaxQueryLimit, defQuery: DefaultQueryLimit}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(s); err != nil {
			return nil, err
		}
	}
	s.ids = ulid.NewGenerator(ulid.WithClock(s.now))
	stmts := append([]string{schemaEvents, schemaPrune}, schemaIndexes()...)
	for _, q := range stmts {
		if _, err := db.Write().ExecContext(ctx, q); err != nil {
			return nil, fmt.Errorf("auditchain: create schema: %w", err)
		}
	}
	return s, nil
}

// Write appends e in a transaction of its own ([sqlitedb.DB.Tx]) and
// returns nil, or the error of [Store.Append] (including [ErrReservedAction]). It makes a Store an
// [audit.Sink] for events that need no caller transaction.
func (s *Store) Write(ctx context.Context, e audit.Event) error {
	return s.db.Tx(ctx, "auditchain.write", func(tx *sqlitedb.Tx) error {
		_, err := s.Append(ctx, tx, e)
		return err
	})
}

// WriteTx is [Store.Append] without the sequence number; it makes a Store
// an [audit.TxSink].
func (s *Store) WriteTx(ctx context.Context, q audit.Querier, e audit.Event) error {
	_, err := s.Append(ctx, q, e)
	return err
}

// Append adds e to the chain through q, the caller's transaction, and
// returns its sequence number, 1 for the first event. The event commits or
// rolls back with that transaction. Append never begins, commits or rolls
// back q and does not keep it.
//
// Append stores e as given: it does not fill the actor or metadata from the
// context; use [audit.Recorder] for that. It sets only an empty ID (a ULID)
// and a zero Time (the clock), and stores times as UTC microseconds. With a
// sealer ([WithSealer]) Details are stored sealed, bound to the event's ID
// and sequence number; a non-empty Details that is not JSON-encodable is an
// error. It returns an error wrapping [audit.ErrInvalidEvent] when Action is
// empty, one wrapping [ErrReservedAction] when Action is [ActionPruned]
// (only [Store.Prune] records that action), the sealer's or the database's
// error otherwise.
func (s *Store) Append(ctx context.Context, q audit.Querier, e audit.Event) (int64, error) {
	if e.Action == ActionPruned {
		return 0, fmt.Errorf("%w: %s is recorded only by Prune", ErrReservedAction, ActionPruned)
	}
	return s.append(ctx, q, e)
}

// append is [Store.Append] without the reserved-action check; Prune uses it
// to record ActionPruned.
func (s *Store) append(ctx context.Context, q audit.Querier, e audit.Event) (int64, error) {
	if e.Action == "" {
		return 0, fmt.Errorf("%w: action is required", audit.ErrInvalidEvent)
	}
	if e.ID == "" {
		e.ID = s.ids.New().String()
	}
	if e.Time.IsZero() {
		e.Time = s.now()
	}
	r := newRow(e)
	r.details = "{}"
	head, err := s.head(ctx, q)
	if err != nil {
		return 0, err
	}
	r.seq, r.prevHash = head.seq+1, head.hash
	if len(e.Details) > 0 {
		doc, err := json.Marshal(e.Details)
		if err != nil {
			return 0, fmt.Errorf("auditchain: encode details: %w", err)
		}
		if s.sealer == nil {
			r.details = string(doc)
		} else if r.sealed, err = s.sealer.Seal(detailsAAD(r.id, r.seq), doc); err != nil {
			return 0, fmt.Errorf("auditchain: seal details: %w", err)
		}
	}
	r.hash = r.compute(r.prevHash)
	if _, err := q.ExecContext(ctx, "INSERT INTO auditchain_events ("+columns+") VALUES (?"+strings.Repeat(", ?", 23)+")", r.args()...); err != nil {
		return 0, fmt.Errorf("auditchain: insert event: %w", err)
	}
	return r.seq, nil
}

func detailsAAD(id string, seq int64) []byte {
	return keyring.AAD("auditchain", "details", id, strconv.FormatInt(seq, 10))
}

// position is a place in the chain: the newest event, or the pruned anchor.
type position struct {
	seq  int64
	hash []byte
}

// head returns the newest event's position, or the pruned anchor when the
// events table is empty, or the genesis position for a new chain.
func (s *Store) head(ctx context.Context, q audit.Querier) (position, error) {
	rows, err := q.QueryContext(ctx, "SELECT seq, hash FROM auditchain_events ORDER BY seq DESC LIMIT 1")
	if err != nil {
		return position{}, fmt.Errorf("auditchain: read chain head: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	if rows.Next() {
		var p position
		if err := rows.Scan(&p.seq, &p.hash); err != nil {
			return position{}, fmt.Errorf("auditchain: read chain head: %w", err)
		}
		return p, nil
	}
	if err := rows.Err(); err != nil {
		return position{}, fmt.Errorf("auditchain: read chain head: %w", err)
	}
	a, found, err := anchor(ctx, q)
	if err != nil {
		return position{}, err
	}
	if found {
		return position{seq: a.seq, hash: a.hash}, nil
	}
	return position{hash: genesis()}, nil
}

// pruned is the pruned prefix: every event up to seq was deleted.
type pruned struct {
	seq, at, count int64
	hash           []byte
}

// anchor returns the pruned prefix, and false when nothing was pruned.
func anchor(ctx context.Context, q audit.Querier) (pruned, bool, error) {
	var a pruned
	err := q.QueryRowContext(ctx, "SELECT through_seq, through_hash, through_at, pruned FROM auditchain_prune WHERE id = 1").
		Scan(&a.seq, &a.hash, &a.at, &a.count)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return pruned{}, false, nil
	case err != nil:
		return pruned{}, false, fmt.Errorf("auditchain: read prune anchor: %w", err)
	}
	return a, true, nil
}
