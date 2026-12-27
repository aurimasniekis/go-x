package auditchain

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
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
// [Store.PrunePreview] reports the count beforehand. [Store.PruneChecked] is
// Prune with a function that can stop it before each batch, and
// [Store.PruneMeasured] also reports how many bytes were removed.
func (s *Store) Prune(ctx context.Context, before time.Time) (int64, error) {
	return s.PruneChecked(ctx, before, nil)
}

// PruneChecked is [Store.Prune] with a check that runs first in each batch's
// transaction, before anything is read or changed there. An error from check
// rolls back that batch and stops the cleanup: PruneChecked returns the number
// of events deleted by the batches already committed, which stay deleted,
// together with that error, so [errors.Is] and [errors.As] see it. A nil check
// behaves like Prune.
//
// check runs in the write transaction of the Store's database and must use tx
// to reach it: another handle, such as a nested [sqlitedb.DB.Tx], waits for
// the lock that tx holds. It must be quick, because the writer waits for it,
// and it must not append to this chain or change its tables.
//
// check can run more than once for one batch, when the database is busy and
// the transaction is retried; an error of its own that satisfies
// [sqlitedb.IsBusy] is retried in the same way. It also runs in the last
// transaction, which finds nothing left to delete, so an error there can come
// after everything was deleted.
func (s *Store) PruneChecked(ctx context.Context, before time.Time, check func(ctx context.Context, tx *sqlitedb.Tx) error) (int64, error) {
	res, err := s.prune(ctx, before, check, false)
	return res.Events, err
}

// PruneResult is what one call of [Store.PruneMeasured] removed.
type PruneResult struct {
	// Events is the number of events deleted.
	Events int64
	// Bytes is the summed length of the values stored in the columns of the
	// deleted events, measured as [Store.PrunePreview] and [Store.Size] do.
	Bytes int64
}

// PruneMeasured is [Store.PruneChecked] that reports how many events and how
// many bytes this call removed. check may be nil. Like [Store.PrunePreview],
// Bytes is an estimate of the data removed, not of the space the database file
// gives back, and the [ActionPruned] events the call appends are not
// subtracted from either number.
//
// Each batch is measured in its own transaction, just before it is deleted,
// and counted only once that transaction has committed. So on an error (from
// check, ctx or the database, wrapped as PruneChecked does) the result is what
// the batches already committed removed, which stays removed. Calls that
// overlap on one chain each report only their own deletions.
//
// Measuring reads each deleted row once more while the write lock is held. Use
// Prune or PruneChecked when the byte count is not needed.
func (s *Store) PruneMeasured(ctx context.Context, before time.Time, check func(ctx context.Context, tx *sqlitedb.Tx) error) (PruneResult, error) {
	return s.prune(ctx, before, check, true)
}

// prune deletes batch after batch for [Store.PruneChecked] and
// [Store.PruneMeasured]. Bytes stays 0 unless measured.
func (s *Store) prune(ctx context.Context, before time.Time, check func(ctx context.Context, tx *sqlitedb.Tx) error, measured bool) (PruneResult, error) {
	var total PruneResult
	var top int64
	for {
		// Every attempt that commits assigns batch anew.
		var batch PruneResult
		err := s.db.Tx(ctx, "auditchain.prune", func(tx *sqlitedb.Tx) error {
			if check != nil {
				if err := check(ctx, tx); err != nil {
					return err
				}
			}
			var err error
			batch, err = s.pruneOnce(ctx, tx, sqlitedb.Millis(before), &top, measured)
			return err
		})
		if err != nil {
			return total, err
		}
		if batch.Events == 0 {
			return total, nil
		}
		total.Events += batch.Events
		total.Bytes += batch.Bytes
	}
}

// PrunePreview reports what [Store.Prune] with the same before would delete,
// without changing anything: events is the number Prune would return, and
// bytes is the summed length of the values stored in those events' columns
// (integers count as their decimal digits). bytes is an estimate of the data
// removed, not of the space the database file gives back: it leaves out row
// and index overhead, and the file does not shrink by itself.
//
// [Store.Size] measures the whole log in the same way.
//
// The table shrinks by less than events rows, and by less than bytes,
// because Prune appends one [ActionPruned] event per batch.
//
// Both numbers come from one read transaction, so they describe the chain at
// that moment; a later Prune can differ when events were written in between.
// Both are 0 when nothing would be deleted. It returns the database's error
// wrapped.
func (s *Store) PrunePreview(ctx context.Context, before time.Time) (events, bytes int64, err error) {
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
		events, bytes, err = s.measure(ctx, tx, " WHERE seq <= ?", newest)
		return err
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
// chain and everything after it are kept. The batch is measured only when
// measured is set.
func (s *Store) pruneOnce(ctx context.Context, q audit.Querier, cutoff int64, top *int64, measured bool) (PruneResult, error) {
	var none PruneResult
	if *top == 0 {
		head, err := s.head(ctx, q)
		if err != nil {
			return none, err
		}
		*top = head.seq
	}
	a, found, err := s.anchor(ctx, q)
	if err != nil {
		return none, err
	}
	var from, already int64
	if found {
		from, already = a.seq, a.count
	}
	// newest is the newest old event; the batch ends at it or after
	// pruneBatch events, whichever comes first.
	newest, found, err := s.pruneBoundary(ctx, q, cutoff, from, *top)
	if err != nil || !found {
		return none, err
	}
	var b pruned
	err = q.QueryRowContext(ctx, "SELECT seq, hash, at FROM (SELECT seq, hash, at FROM "+s.tables.Events+
		" WHERE seq > ? AND seq <= ? ORDER BY seq LIMIT ?) ORDER BY seq DESC LIMIT 1", from, newest, s.pruneBatch).
		Scan(&b.seq, &b.hash, &b.at)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return none, nil
	case err != nil:
		return none, fmt.Errorf("auditchain: find prune boundary: %w", err)
	}
	var size int64
	if measured {
		// The same rows the DELETE below removes.
		if _, size, err = s.measure(ctx, q, " WHERE seq <= ?", b.seq); err != nil {
			return none, err
		}
	}
	res, err := q.ExecContext(ctx, "DELETE FROM "+s.tables.Events+" WHERE seq <= ?", b.seq)
	if err != nil {
		return none, fmt.Errorf("auditchain: delete events: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return none, fmt.Errorf("auditchain: delete events: %w", err)
	}
	if n == 0 {
		return none, nil
	}
	if _, err := q.ExecContext(ctx, "INSERT INTO "+s.tables.Prune+` (id, through_seq, through_hash, through_at, pruned)
		VALUES (1, ?, ?, ?, ?) ON CONFLICT (id) DO UPDATE SET through_seq = excluded.through_seq,
		through_hash = excluded.through_hash, through_at = excluded.through_at, pruned = excluded.pruned`,
		b.seq, b.hash, b.at, already+n); err != nil {
		return none, fmt.Errorf("auditchain: record prune anchor: %w", err)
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
		return none, err
	}
	return PruneResult{Events: n, Bytes: size}, nil
}
