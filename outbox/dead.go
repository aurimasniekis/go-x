package outbox

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

const (
	// DefaultDeadLimit is how many messages [Relay.ListDead] returns when
	// [ListDeadOptions.Limit] is not set.
	DefaultDeadLimit = 100
	// MaxDeadLimit is the most messages one [Relay.ListDead] page holds.
	MaxDeadLimit = 1000
)

// ErrInvalidCursor is returned, wrapped, by [Relay.ListDead] for a
// [ListDeadOptions.Cursor] that is not a cursor it returned.
var ErrInvalidCursor = errors.New("outbox: invalid cursor")

// ListDeadOptions selects a page of [Relay.ListDead]. The zero value is the
// first page of [DefaultDeadLimit] messages.
type ListDeadOptions struct {
	// Limit caps the page size. 0 or less means [DefaultDeadLimit]; values
	// above [MaxDeadLimit] are lowered to it.
	Limit int
	// Cursor continues after the last message of a previous page: pass that
	// page's [DeadPage.NextCursor]. Empty starts with the newest.
	Cursor string
}

// DeadPage is one page of dead-lettered messages from [Relay.ListDead].
type DeadPage struct {
	// Messages are the dead-lettered messages of this page. Their DeadAt is
	// always set. Headers and payloads are not read.
	Messages []Failure
	// NextCursor continues after the last message. It is empty when there
	// are no more.
	NextCursor string
}

// ListDead returns one page of the dead-lettered messages, the most recently
// dead-lettered first (ties by ID, descending). Page through them by passing
// [DeadPage.NextCursor] as [ListDeadOptions.Cursor]. Messages requeued,
// purged or newly dead-lettered between two calls do not repeat or skip the
// others; a message that dies after the first page was read (also one that
// was requeued and died again) is newer than the cursor and shows up only in
// a new listing. The cursor is opaque. [Status.Dead] counts the same
// messages. It returns an error wrapping [ErrInvalidCursor] for an unusable
// cursor, and the database error otherwise.
func (r *Relay) ListDead(ctx context.Context, o ListDeadOptions) (DeadPage, error) {
	limit := o.Limit
	if limit <= 0 {
		limit = DefaultDeadLimit
	}
	limit = min(limit, MaxDeadLimit)

	query := `SELECT id, subject, type, attempts, last_error, created_at, dead_at, next_attempt_at FROM {t}
WHERE dead_at IS NOT NULL`
	var args []any
	if o.Cursor != "" {
		deadAt, id, err := decodeCursor(o.Cursor)
		if err != nil {
			return DeadPage{}, err
		}
		query += ` AND (dead_at, id) < (?, ?)`
		args = append(args, deadAt, id)
	}
	query += ` ORDER BY dead_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1) // one more tells whether there is a next page

	rs, err := r.db.QueryContext(ctx, r.table.sql(query), args...)
	if err != nil {
		return DeadPage{}, fmt.Errorf("outbox: list dead: %w", err)
	}
	msgs, err := scanFailures(rs)
	if err != nil {
		return DeadPage{}, fmt.Errorf("outbox: list dead: %w", err)
	}
	p := DeadPage{Messages: msgs}
	if len(msgs) > limit {
		p.Messages = msgs[:limit]
		last := p.Messages[limit-1]
		p.NextCursor = encodeCursor(sqlitedb.Millis(last.DeadAt), last.ID)
	}
	return p, nil
}

// scanFailures reads rows of id, subject, type, attempts, last_error,
// created_at, dead_at and next_attempt_at, and closes rs.
func scanFailures(rs *sql.Rows) ([]Failure, error) {
	defer func() { _ = rs.Close() }() // a read-only result set; Err below reports failures
	var out []Failure
	for rs.Next() {
		var (
			f       Failure
			created int64
			dead    sql.NullInt64
			next    int64
		)
		if err := rs.Scan(&f.ID, &f.Subject, &f.Type, &f.Attempts, &f.LastError, &created, &dead, &next); err != nil {
			return nil, fmt.Errorf("scan row: %w", err)
		}
		f.CreatedAt = sqlitedb.FromMillis(created)
		if dead.Valid {
			f.DeadAt = sqlitedb.FromMillis(dead.Int64)
			f.GivenUp = next == 0
		}
		out = append(out, f)
	}
	if err := rs.Err(); err != nil {
		return nil, fmt.Errorf("read rows: %w", err)
	}
	return out, nil
}

// encodeCursor returns the cursor for the position (deadAt, id). The ID is
// last because it may contain the separator.
func encodeCursor(deadAt int64, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte("v1." + strconv.FormatInt(deadAt, 10) + "." + id))
}

func decodeCursor(c string) (deadAt int64, id string, err error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err == nil {
		parts := strings.SplitN(string(raw), ".", 3)
		if len(parts) == 3 && parts[0] == "v1" {
			if deadAt, err = strconv.ParseInt(parts[1], 10, 64); err == nil {
				return deadAt, parts[2], nil
			}
		}
	}
	return 0, "", fmt.Errorf("%w: not a cursor of this listing", ErrInvalidCursor)
}
