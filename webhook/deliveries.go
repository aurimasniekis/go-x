package webhook

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// State is the state of a delivery.
type State string

// The states of a delivery.
const (
	// StatePending means it waits to be sent at NextAt.
	StatePending State = "pending"
	// StateSending means a sender holds its lease.
	StateSending State = "sending"
	// StateSucceeded means the receiver answered 2xx.
	StateSucceeded State = "succeeded"
	// StateFailed means it will not be sent again unless retried.
	StateFailed State = "failed"
)

// Delivery is one event for one endpoint.
type Delivery struct {
	ID         string
	EventID    string
	EventType  string
	EndpointID string
	State      State
	// Attempts counts the sends since the delivery was created or last
	// retried.
	Attempts int
	// NextAt is when a pending delivery is due.
	NextAt time.Time
	// LastStatus is the HTTP status of the last attempt, 0 without a
	// response.
	LastStatus int
	// LastError is the class of the last failure, such as "status 500" or
	// "timeout"; it holds nothing the receiver sent but the status code.
	LastError string
	CreatedAt time.Time
	// FinishedAt is when it succeeded or failed, zero before that.
	FinishedAt time.Time
}

// Attempt is one send of a delivery.
type Attempt struct {
	ID         string
	DeliveryID string
	StartedAt  time.Time
	Duration   time.Duration
	// Status is the HTTP status, 0 without a response.
	Status int
	// Error is empty for a 2xx answer.
	Error string
}

// Limits of [Hooks.Deliveries].
const (
	DefaultDeliveryLimit = 100
	MaxDeliveryLimit     = 1000
)

// DeliveryFilter selects deliveries. Empty fields do not filter.
type DeliveryFilter struct {
	EndpointID string
	EventID    string
	State      State
	// Before returns deliveries older than the one with this ID: pass the
	// last ID of a page to get the next.
	Before string
	// Limit caps the result; zero or less means [DefaultDeliveryLimit], and
	// more than [MaxDeliveryLimit] is lowered to it.
	Limit int
}

// Deliveries returns the deliveries matching f, newest first, read through q.
func (h *Hooks) Deliveries(ctx context.Context, q Querier, f DeliveryFilter) ([]Delivery, error) {
	var (
		where []string
		args  []any
	)
	add := func(cond, value string) {
		if value != "" {
			where = append(where, cond)
			args = append(args, value)
		}
	}
	add("d.endpoint_id = ?", f.EndpointID)
	add("d.event_id = ?", f.EventID)
	add("d.state = ?", string(f.State))
	add("d.id < ?", f.Before)
	limit := f.Limit
	if limit <= 0 {
		limit = DefaultDeliveryLimit
	}
	args = append(args, min(limit, MaxDeliveryLimit))
	query := `SELECT d.id, d.event_id, v.type, d.endpoint_id, d.state, d.attempts, d.next_at, d.last_status, d.last_error, d.created_at, d.finished_at
FROM {d} AS d CROSS JOIN {v} AS v ON v.id = d.event_id` // CROSS keeps d the outer loop, for its indexes
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY d.id DESC LIMIT ?"
	var out []Delivery
	err := each(ctx, q, func(rows *sql.Rows) error {
		var d Delivery
		var next, created, finished int64
		err := rows.Scan(&d.ID, &d.EventID, &d.EventType, &d.EndpointID, &d.State, &d.Attempts, &next, &d.LastStatus, &d.LastError, &created, &finished)
		d.NextAt, d.CreatedAt, d.FinishedAt = timeOf(next), timeOf(created), timeOf(finished)
		out = append(out, d)
		if err != nil {
			return fmt.Errorf("delivery: %w", err)
		}
		return nil
	}, h.sql(query), args...)
	if err != nil {
		return nil, fmt.Errorf("webhook: list deliveries: %w", err)
	}
	return out, nil
}

// Attempts returns the recorded sends of a delivery, oldest first; none for
// an unknown ID. A send cut off by a shutdown or a crash leaves no record.
func (h *Hooks) Attempts(ctx context.Context, q Querier, deliveryID string) ([]Attempt, error) {
	var out []Attempt
	err := each(ctx, q, func(rows *sql.Rows) error {
		var a Attempt
		var started, ms int64
		err := rows.Scan(&a.ID, &a.DeliveryID, &started, &ms, &a.Status, &a.Error)
		a.StartedAt, a.Duration = timeOf(started), time.Duration(ms)*time.Millisecond
		out = append(out, a)
		if err != nil {
			return fmt.Errorf("attempt: %w", err)
		}
		return nil
	}, h.sql("SELECT id, delivery_id, started_at, duration_ms, status, error FROM {a} WHERE delivery_id = ? ORDER BY id"), deliveryID)
	if err != nil {
		return nil, fmt.Errorf("webhook: list attempts: %w", err)
	}
	return out, nil
}

// Retry makes a delivery due now, through the caller's transaction q, and
// wakes [Hooks.Run] after it commits. A failed or succeeded delivery becomes
// pending again with a fresh count of attempts; a pending one only loses its
// pause; one being sent is left alone. It returns an error wrapping
// [ErrNotFound] for an unknown ID. A delivery of a disabled endpoint waits
// until the endpoint is enabled.
func (h *Hooks) Retry(ctx context.Context, q TxQuerier, deliveryID string) error {
	if q == nil {
		return fmt.Errorf("%w: nil querier", ErrInvalidOption)
	}
	var state State
	err := q.QueryRowContext(ctx, h.sql("SELECT state FROM {d} WHERE id = ?"), deliveryID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound("delivery")
	}
	if err != nil {
		return fmt.Errorf("webhook: retry: %w", err)
	}
	if state == StateSending {
		return nil
	}
	_, err = q.ExecContext(ctx, h.sql(`UPDATE {d} SET attempts = CASE WHEN state = 'pending' THEN attempts ELSE 0 END,
state = 'pending', next_at = ?, finished_at = 0 WHERE id = ?`), h.now(), deliveryID)
	if err != nil {
		return fmt.Errorf("webhook: retry: %w", err)
	}
	q.AfterCommit(h.kick)
	return nil
}

const (
	purgeBatch = 500

	finishedSQL = "SELECT id, event_id FROM {d} WHERE finished_at > 0 AND finished_at < ? ORDER BY finished_at LIMIT ?"
	// The arguments of these are JSON arrays of IDs.
	purgeDeliveriesSQL = "DELETE FROM {d} WHERE id IN (SELECT value FROM json_each(?))"
	purgeEventsSQL     = `DELETE FROM {v} WHERE id IN (SELECT value FROM json_each(?))
AND NOT EXISTS (SELECT 1 FROM {d} AS d WHERE d.event_id = {v}.id)`
	// previewSQL counts what Purge removes and adds up the bytes of the text
	// and blob columns of those rows. One statement sees one state of the
	// database. An event goes when none of its deliveries stays.
	previewSQL = `WITH p AS (SELECT id, event_id FROM {d} WHERE finished_at > 0 AND finished_at < ?)
SELECT (SELECT count(*) FROM p),
(SELECT ifnull(sum(octet_length(id) + octet_length(event_id) + octet_length(endpoint_id) + octet_length(state)
  + octet_length(lease_token) + octet_length(last_error)), 0) FROM {d} WHERE id IN (SELECT id FROM p))
+ (SELECT ifnull(sum(octet_length(id) + octet_length(delivery_id) + octet_length(error)), 0)
  FROM {a} WHERE delivery_id IN (SELECT id FROM p))
+ (SELECT ifnull(sum(octet_length(v.id) + octet_length(v.type) + octet_length(v.body)), 0) FROM {v} AS v
  WHERE v.id IN (SELECT event_id FROM p)
  AND NOT EXISTS (SELECT 1 FROM {d} AS d WHERE d.event_id = v.id AND NOT (d.finished_at > 0 AND d.finished_at < ?)))`
)

// Purge deletes deliveries that finished, successfully or not, before the
// given time, with their attempts and the events that have no delivery left
// then. It returns how many deliveries it deleted. It works in batches of its
// own transactions, so it keeps what was deleted when it fails part way.
// [Hooks.Run] calls it with [WithRetention]. [Hooks.PurgePreview] shows what
// it would remove, and [Hooks.PurgeTx] purges in the caller's transaction.
func (h *Hooks) Purge(ctx context.Context, before time.Time) (int64, error) {
	var total int64
	for {
		var n int
		err := h.db.Tx(ctx, "webhook.purge", func(tx *sqlitedb.Tx) error {
			var err error
			n, err = h.purgeOnce(ctx, tx, before)
			return err
		})
		if err != nil {
			return total, fmt.Errorf("webhook: purge: %w", err)
		}
		total += int64(n)
		if n < purgeBatch {
			return total, nil
		}
	}
}

// PurgeTx is [Hooks.Purge] in the caller's transaction q, for one batch of at
// most 500 deliveries, the longest finished first. It returns how many it
// deleted and whether there may be more: call it again, best in a new
// transaction each time, until more is false. It returns an error wrapping
// [ErrInvalidOption] for a nil q. On any other error roll the transaction
// back: committing it could keep events that no delivery refers to.
func (h *Hooks) PurgeTx(ctx context.Context, q TxQuerier, before time.Time) (deleted int64, more bool, err error) {
	if q == nil {
		return 0, false, fmt.Errorf("%w: nil querier", ErrInvalidOption)
	}
	n, err := h.purgeOnce(ctx, q, before)
	if err != nil {
		return 0, false, fmt.Errorf("webhook: purge: %w", err)
	}
	return int64(n), n == purgeBatch, nil
}

// purgeOnce deletes one batch through q, which must be a transaction, and
// returns the number of deliveries deleted.
func (h *Hooks) purgeOnce(ctx context.Context, q Querier, before time.Time) (int, error) {
	var ids, events []string
	err := each(ctx, q, func(rows *sql.Rows) error {
		var id, event string
		err := rows.Scan(&id, &event)
		ids, events = append(ids, id), append(events, event)
		return err //nolint:wrapcheck // each wraps it
	}, h.sql(finishedSQL), sqlitedb.Millis(before), purgeBatch)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	if _, err := q.ExecContext(ctx, h.sql(purgeDeliveriesSQL), jsonList(ids)); err != nil {
		return 0, fmt.Errorf("delete deliveries: %w", err)
	}
	if _, err := q.ExecContext(ctx, h.sql(purgeEventsSQL), jsonList(events)); err != nil {
		return 0, fmt.Errorf("delete events: %w", err)
	}
	return len(ids), nil
}

// PurgePreview reports what [Hooks.Purge] with the same before would remove,
// without removing it: the number of deliveries, which Purge returns, and an
// estimate of the bytes of the deliveries, their attempts and the events that
// go with them. The bytes count the text and blob columns only, not integers,
// indexes or free space. It reads and takes no write lock.
//
// The two agree for the same before unless a delivery is retried, or an
// endpoint deleted, between them; with a before in the past, nothing that
// finishes meanwhile is added.
func (h *Hooks) PurgePreview(ctx context.Context, before time.Time) (deliveries, bytes int64, err error) {
	ms := sqlitedb.Millis(before)
	err = h.db.Read().QueryRowContext(ctx, h.sql(previewSQL), ms, ms).Scan(&deliveries, &bytes)
	if err != nil {
		return 0, 0, fmt.Errorf("webhook: preview purge: %w", err)
	}
	return deliveries, bytes, nil
}

// jsonList encodes IDs for json_each.
func jsonList(ids []string) string {
	if len(ids) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(ids) // strings always encode
	return string(b)
}
