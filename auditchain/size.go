package auditchain

import (
	"context"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Size reports how large the whole log is, measured exactly like
// [Store.PrunePreview]: events is the number of stored events, the
// [ActionPruned] ones and the newest one that [Store.Prune] always keeps
// included, and bytes is the summed length of the values stored in their
// columns (integers count as their decimal digits). Events that were pruned
// are not counted. bytes is an estimate of the data held, not of the size of
// the database file: it leaves out row and index overhead, free pages and the
// prune anchor table.
//
// Size reads the whole events table, so its cost grows with the log.
//
// Both numbers come from one read, so they describe the chain at one moment.
// Both are 0 for an empty log. It returns the database's error wrapped.
func (s *Store) Size(ctx context.Context) (events, bytes int64, err error) {
	err = s.db.ReadTx(ctx, "auditchain.size", func(tx *sqlitedb.Tx) error {
		var err error
		events, bytes, err = s.measure(ctx, tx, "")
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	return events, bytes, nil
}

// measure counts the events matched by where (a WHERE clause with its leading
// space, or "" for all) and adds up the lengths of their stored values. It is
// the one definition of the size that [Store.Size], [Store.PrunePreview]
// and [Store.PruneMeasured] report. It returns the database's error wrapped.
func (s *Store) measure(ctx context.Context, q audit.Querier, where string, args ...any) (events, bytes int64, err error) {
	// The stored columns hold no NULLs, so their lengths can be added up.
	size := "octet_length(" + strings.ReplaceAll(columns, ", ", ") + octet_length(") + ")"
	// SUM over no rows is NULL.
	err = q.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM("+size+"), 0) FROM "+s.tables.Events+where, args...).
		Scan(&events, &bytes)
	if err != nil {
		return 0, 0, fmt.Errorf("auditchain: measure events: %w", err)
	}
	return events, bytes, nil
}
