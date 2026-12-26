package auditchain

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// defaultPruneBatch bounds the events one transaction of [Store.Prune]
// deletes, so that the writer is never held for long.
const defaultPruneBatch = 5000

// ActionPruned is the Action of the event [Store.Prune] appends after each
// batch it deletes. The action is reserved: [Store.Append] and [Store.Write]
// refuse it with [ErrReservedAction].
const ActionPruned = "audit.pruned"

// Prune deletes the oldest events recorded before the given time and
// returns how many it deleted. Pruning is a prefix cut: the events up to
// and including the newest one older than before go, even if a later event
// has an earlier time, and the newest event of the chain is always kept.
//
// The hash of the last deleted event is kept as an anchor, so [Store.Verify]
// still checks everything that remains, and each batch appends an
// ActionPruned event (actor from [audit.ActorFrom], else a system actor)
// recording the range, the count and the anchor hash. Prune works in batches
// of 5000 events, one transaction each, and stops when a batch deletes
// nothing, so a range whose event times are out of sequence is still cut
// in full; if it fails midway the batches already done stay done. It returns
// the database's error wrapped.
//
// The cut is decided once, against the chain as it was when Prune started:
// the events that Prune itself appends are never deleted by the same call.
// Because of those events the table shrinks by less than the returned count.
// [Store.PrunePreview] reports the count beforehand.
func (s *Store) Prune(ctx context.Context, before time.Time) (int64, error) {
	var total, top int64
	for {
		var n int64
		err := s.db.Tx(ctx, "auditchain.prune", func(tx *sqlitedb.Tx) error {
			var err error
			n, err = s.pruneOnce(ctx, tx, sqlitedb.Millis(before), &top)
			return err
		})
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, nil
		}
		total += n
	}
}

// PrunePreview reports what [Store.Prune] with the same before would delete,
// without changing anything: events is the number Prune would return, and
// bytes is the summed length of the values stored in those events' columns
// (integers count as their decimal digits). bytes is an estimate of the data
// removed, not of the space the database file gives back: it leaves out row
// and index overhead, and the file does not shrink by itself.
//
// The table shrinks by less than events rows, and by less than bytes,
// because Prune appends one [ActionPruned] event per batch.
//
// Both numbers come from one read transaction, so they describe the chain at
// that moment; a later Prune can differ when events were written in between.
// Both are 0 when nothing would be deleted. It returns the database's error
// wrapped.
func (s *Store) PrunePreview(ctx context.Context, before time.Time) (events, bytes int64, err error) {
	// The stored columns hold no NULLs, so their lengths can be added up.
	size := "octet_length(" + strings.ReplaceAll(columns, ", ", ") + octet_length(") + ")"
	err = s.db.ReadTx(ctx, "auditchain.prune_preview", func(tx *sqlitedb.Tx) error {
		events, bytes = 0, 0 // ReadTx runs fn again on SQLITE_BUSY
		head, err := s.head(ctx, tx)
		if err != nil {
			return err
		}
		a, _, err := s.anchor(ctx, tx)
		if err != nil {
			return err
		}
		newest, found, err := s.pruneBoundary(ctx, tx, sqlitedb.Millis(before), a.seq, head.seq)
		if err != nil || !found {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*), SUM("+size+") FROM "+s.tables.Events+
			" WHERE seq <= ?", newest).Scan(&events, &bytes); err != nil {
			return fmt.Errorf("auditchain: measure prunable events: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return events, bytes, nil
}

// pruneBoundary returns the sequence number of the newest event a prune
// removes: the newest one older than cutoff, after the anchor from and before
// the head top. found is false when there is none. Every event up to it goes,
// whatever its time.
func (s *Store) pruneBoundary(ctx context.Context, q audit.Querier, cutoff, from, top int64) (newest int64, found bool, err error) {
	err = q.QueryRowContext(ctx, "SELECT seq FROM "+s.tables.Events+
		" WHERE at < ? AND seq > ? AND seq < ? ORDER BY seq DESC LIMIT 1", cutoff, from, top).Scan(&newest)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("auditchain: find prune boundary: %w", err)
	}
	return newest, true, nil
}

// pruneOnce deletes one batch. top is the head sequence number when Prune
// started (0 until the first batch reads it); the newest event of that
// chain and everything after it are kept.
func (s *Store) pruneOnce(ctx context.Context, q audit.Querier, cutoff int64, top *int64) (int64, error) {
	if *top == 0 {
		head, err := s.head(ctx, q)
		if err != nil {
			return 0, err
		}
		*top = head.seq
	}
	a, found, err := s.anchor(ctx, q)
	if err != nil {
		return 0, err
	}
	var from, already int64
	if found {
		from, already = a.seq, a.count
	}
	// newest is the newest old event; the batch ends at it or after
	// pruneBatch events, whichever comes first.
	newest, found, err := s.pruneBoundary(ctx, q, cutoff, from, *top)
	if err != nil || !found {
		return 0, err
	}
	var b pruned
	err = q.QueryRowContext(ctx, "SELECT seq, hash, at FROM (SELECT seq, hash, at FROM "+s.tables.Events+
		" WHERE seq > ? AND seq <= ? ORDER BY seq LIMIT ?) ORDER BY seq DESC LIMIT 1", from, newest, s.pruneBatch).
		Scan(&b.seq, &b.hash, &b.at)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("auditchain: find prune boundary: %w", err)
	}
	res, err := q.ExecContext(ctx, "DELETE FROM "+s.tables.Events+" WHERE seq <= ?", b.seq)
	if err != nil {
		return 0, fmt.Errorf("auditchain: delete events: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("auditchain: delete events: %w", err)
	}
	if n == 0 {
		return 0, nil
	}
	if _, err := q.ExecContext(ctx, "INSERT INTO "+s.tables.Prune+` (id, through_seq, through_hash, through_at, pruned)
		VALUES (1, ?, ?, ?, ?) ON CONFLICT (id) DO UPDATE SET through_seq = excluded.through_seq,
		through_hash = excluded.through_hash, through_at = excluded.through_at, pruned = excluded.pruned`,
		b.seq, b.hash, b.at, already+n); err != nil {
		return 0, fmt.Errorf("auditchain: record prune anchor: %w", err)
	}
	actor, ok := audit.ActorFrom(ctx)
	if !ok {
		actor = audit.Actor{Kind: audit.KindSystem, ID: "auditchain"}
	}
	ev := audit.Event{
		Action: ActionPruned, Outcome: audit.OutcomeSuccess, Actor: actor,
		// Target ID and Name sit in hashed plain columns, so Verify can
		// check the anchor against this event without the sealer's key.
		Target:  audit.Target{Kind: "audit", ID: strconv.FormatInt(b.seq, 10), Name: hex.EncodeToString(b.hash)},
		Details: map[string]any{"through_seq": b.seq, "through_hash": hex.EncodeToString(b.hash), "deleted": n, "reason": "retention"},
	}
	if _, err := s.append(ctx, q, ev); err != nil {
		return 0, err
	}
	return n, nil
}
