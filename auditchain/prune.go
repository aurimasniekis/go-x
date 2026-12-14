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
// batch it deletes.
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
// nothing; if it fails midway the batches already done stay done. It returns
// the database's error wrapped.
func (s *Store) Prune(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		var n int64
		err := s.db.Tx(ctx, "auditchain.prune", func(tx *sqlitedb.Tx) error {
			var err error
			n, err = s.pruneOnce(ctx, tx, sqlitedb.Micros(before))
			return err
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < s.pruneBatch {
			return total, nil
		}
	}
}

func (s *Store) pruneOnce(ctx context.Context, q audit.Querier, cutoff int64) (int64, error) {
	head, err := s.head(ctx, q)
	if err != nil {
		return 0, err
	}
	a, found, err := anchor(ctx, q)
	if err != nil {
		return 0, err
	}
	var from, already int64
	if found {
		from, already = a.seq, a.count
	}
	var b pruned
	err = q.QueryRowContext(ctx, `SELECT seq, hash, at FROM auditchain_events
		WHERE at < ? AND seq > ? AND seq <= ? ORDER BY seq DESC LIMIT 1`, cutoff, from, min(head.seq-1, from+s.pruneBatch)).
		Scan(&b.seq, &b.hash, &b.at)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("auditchain: find prune boundary: %w", err)
	}
	res, err := q.ExecContext(ctx, "DELETE FROM auditchain_events WHERE seq <= ?", b.seq)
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
	if _, err := q.ExecContext(ctx, `INSERT INTO auditchain_prune (id, through_seq, through_hash, through_at, pruned)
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
		Target:  audit.Target{Kind: "audit", ID: strconv.FormatInt(b.seq, 10)},
		Details: map[string]any{"through_seq": b.seq, "through_hash": hex.EncodeToString(b.hash), "deleted": n, "reason": "retention"},
	}
	if _, err := s.Append(ctx, q, ev); err != nil {
		return 0, err
	}
	return n, nil
}
