package webhook

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Event is something that happened, to be sent to the endpoints that want it.
type Event struct {
	// ID identifies the event to receivers: 1 to 255 visible ASCII
	// characters. Empty means generate "whv_" and a ULID.
	ID string
	// Type is what endpoint patterns match: dot-separated parts of letters,
	// digits, "_" and "-", at most 255 bytes, such as "user.created".
	Type string
	// Data is encoded with encoding/json as the body's "data".
	Data any
}

// bodyTime is the format of "created_at" in a body: RFC 3339, UTC,
// milliseconds.
const bodyTime = "2006-01-02T15:04:05.000Z"

type payload struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	CreatedAt string          `json:"created_at"`
	Data      json.RawMessage `json:"data"`
}

func validEventID(id string) bool {
	return len(id) <= maxNameLen && !slices.ContainsFunc([]byte(id), func(c byte) bool { return c <= ' ' || c > '~' })
}

func invalidEvent(err error, msg string) error {
	if err == nil {
		err = ErrInvalidEvent
	} else {
		err = fmt.Errorf("%w: %w", ErrInvalidEvent, err)
	}
	return fail(apperr.CodeInvalid, err, msg)
}

// Enqueue records e, through the caller's transaction q, for every enabled
// endpoint with a matching pattern, and returns the event ID. The deliveries
// exist only if q commits; [Hooks.Run] is woken then, which is why q is a
// [TxQuerier]. It does no network I/O.
//
// The body, {"id","type","created_at","data"}, is encoded once and stored
// once. When no endpoint matches nothing is stored, and a repeated ID is then
// not noticed.
//
// It returns an error wrapping [ErrInvalidEvent] for an unusable ID, type or
// data, [ErrDuplicate] when an event with e.ID is stored, and the database
// error otherwise.
func (h *Hooks) Enqueue(ctx context.Context, q TxQuerier, e Event) (string, error) {
	if q == nil {
		return "", fmt.Errorf("%w: nil querier", ErrInvalidOption)
	}
	if !validType(e.Type) {
		return "", invalidEvent(nil, "invalid event type")
	}
	if !validEventID(e.ID) {
		return "", invalidEvent(nil, "invalid event id")
	}
	data, err := json.Marshal(e.Data)
	if err != nil {
		return "", invalidEvent(err, "event data cannot be encoded")
	}
	if e.ID == "" {
		e.ID = h.newID(eventPrefix)
	}
	endpoints, err := h.matching(ctx, q, e.Type)
	if err != nil {
		return "", fmt.Errorf("webhook: enqueue: %w", err)
	}
	if len(endpoints) == 0 {
		return e.ID, nil
	}
	now := h.cfg.clk.Now()
	body, err := json.Marshal(payload{ID: e.ID, Type: e.Type, CreatedAt: now.UTC().Format(bodyTime), Data: data})
	if err != nil {
		return "", invalidEvent(err, "event data cannot be encoded")
	}
	ms := sqlitedb.Millis(now)
	_, err = q.ExecContext(ctx, h.sql("INSERT INTO {v} (id, type, body, created_at) VALUES (?, ?, ?, ?)"), e.ID, e.Type, body, ms)
	if sqlitedb.IsConstraint(err) {
		return "", fail(apperr.CodeAlreadyExists, ErrDuplicate, "the event is already stored")
	}
	if err != nil {
		return "", fmt.Errorf("webhook: enqueue: %w", err)
	}
	for _, ep := range endpoints {
		_, err = q.ExecContext(ctx, h.sql(`INSERT INTO {d} (id, event_id, endpoint_id, state, attempts, next_at, created_at)
VALUES (?, ?, ?, 'pending', 0, ?, ?)`), h.newID(deliveryPrefix), e.ID, ep, ms, ms)
		if err != nil {
			return "", fmt.Errorf("webhook: enqueue: %w", err)
		}
	}
	q.AfterCommit(h.kick)
	return e.ID, nil
}

// matching returns the enabled endpoints that want events of type t.
func (h *Hooks) matching(ctx context.Context, q Querier, t string) ([]string, error) {
	var out []string
	err := each(ctx, q, func(rows *sql.Rows) error {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return fmt.Errorf("endpoint: %w", err)
		}
		var patterns []string
		if err := json.Unmarshal([]byte(raw), &patterns); err != nil {
			return fmt.Errorf("endpoint %s: decode events: %w", id, err)
		}
		if slices.ContainsFunc(patterns, func(p string) bool { return matches(p, t) }) {
			out = append(out, id)
		}
		return nil
	}, h.sql("SELECT id, events FROM {e} WHERE disabled_at = 0 ORDER BY id"))
	return out, err
}
