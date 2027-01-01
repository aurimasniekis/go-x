package auditbuffer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Status is for metrics and alerts. Alert when Lost grows, Full or Dead is
// set, and when Oldest or PendingBytes grows large.
type Status struct {
	// Pending and PendingBytes are the events waiting for delivery and
	// their encoded size.
	Pending, PendingBytes int64
	Dead                  int64         // refused by the destination for good; kept
	Lost                  uint64        // refused because full or not storable, since start
	Delivered             uint64        // since start
	Oldest                time.Duration // age of the oldest pending event
	LastDelivered         time.Time     // zero when nothing was delivered since start
	LastError             string        // latest failed delivery since start, cut to 500 bytes
	// Full is true while ordinary events are refused: the limits without the
	// reserve are reached, or an event did not fit and none was stored since.
	Full bool
}

// Status reads the counts from the database and the since-start figures from
// the buffer. It returns the database error.
func (b *Buffer) Status(ctx context.Context) (Status, error) {
	var (
		st     Status
		used   usage
		deadB  int64
		oldest sql.NullInt64
	)
	err := b.db.ReadTx(ctx, "auditbuffer.status", func(tx *sqlitedb.Tx) error {
		err := tx.QueryRowContext(ctx, b.sql("SELECT events, bytes FROM {t}_usage")).Scan(&used.events, &used.bytes)
		if err != nil {
			return fmt.Errorf("read usage: %w", err)
		}
		err = tx.QueryRowContext(ctx, b.sql("SELECT COUNT(*), COALESCE(SUM(length(payload)), 0) FROM {t} WHERE dead_at IS NOT NULL")).
			Scan(&st.Dead, &deadB)
		if err != nil {
			return fmt.Errorf("count dead events: %w", err)
		}
		err = tx.QueryRowContext(ctx, b.sql("SELECT created_at FROM {t} WHERE published_at IS NULL AND dead_at IS NULL ORDER BY created_at LIMIT 1")).
			Scan(&oldest)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read oldest event: %w", err)
		}
		return nil
	})
	if err != nil {
		return Status{}, fmt.Errorf("auditbuffer: read status: %w", err)
	}
	st.Pending, st.PendingBytes = used.events-st.Dead, used.bytes-deadB
	if oldest.Valid {
		st.Oldest = max(b.clk.Now().Sub(sqlitedb.FromMillis(oldest.Int64)), 0)
	}
	l := b.limits(false)
	b.mu.Lock()
	defer b.mu.Unlock()
	st.Lost, st.Delivered, st.LastDelivered, st.LastError = b.lost, b.delivered, b.lastDelivered, b.lastError
	st.Full = used.events >= l.events || used.bytes >= l.bytes || b.refusing
	return st, nil
}

// Requeue makes every dead event pending again, in its old place by age, and
// returns how many there were. Use it after the destination was fixed. It
// returns the database error.
func (b *Buffer) Requeue(ctx context.Context) (int64, error) {
	n, err := b.relay.RequeueDead(ctx)
	if err != nil {
		return 0, fmt.Errorf("auditbuffer: requeue: %w", err)
	}
	b.wake()
	return n, nil
}
