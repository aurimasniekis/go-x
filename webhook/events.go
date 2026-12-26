package webhook

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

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
	// Data is encoded with encoding/json as the "data" of the module's body,
	// {"id","type","created_at","data"}.
	Data any
	// Body, when not nil, is the complete request body instead: any JSON
	// value, sent and signed byte for byte. Data must then be nil. The module
	// adds nothing to it, so put the event ID into it yourself, the same as
	// ID: receivers can rely only on what is signed.
	Body []byte
	// EndpointID, when set, sends the event to that endpoint only, whatever
	// its patterns: for a "send a test event" button, for example. The
	// request is the same as for any event, so Type is still required and is
	// all a receiver can tell it by.
	//
	// It does not widen what [Event.ID] means: an ID is stored once, whether
	// its event went to one endpoint or to all that matched, and cannot be
	// enqueued again for another endpoint. Leave ID empty to send a test more
	// than once. [Hooks.Retry] sends the delivery again, to the same
	// endpoint.
	EndpointID string
}

// MaxBodySize is the largest request body [Hooks.Enqueue] accepts, in bytes:
// 1 MiB, counted after encoding.
const MaxBodySize = 1 << 20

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

// encodeBody returns the request body of e.
func encodeBody(e *Event, now time.Time) ([]byte, error) {
	body := e.Body
	switch {
	case body == nil:
		data, err := json.Marshal(e.Data)
		if err != nil {
			return nil, invalidEvent(err, "event data cannot be encoded")
		}
		body, err = json.Marshal(payload{ID: e.ID, Type: e.Type, CreatedAt: now.UTC().Format(bodyTime), Data: data})
		if err != nil {
			return nil, invalidEvent(err, "event data cannot be encoded")
		}
	case e.Data != nil:
		return nil, invalidEvent(nil, "an event has data or a body, not both")
	}
	if len(body) > MaxBodySize {
		return nil, invalidEvent(nil, "event body is over 1 MiB")
	}
	if e.Body != nil && !json.Valid(body) {
		return nil, invalidEvent(nil, "event body is not valid JSON")
	}
	return body, nil
}

// Enqueue records e, through the caller's transaction q, for every enabled
// endpoint with a matching pattern, and returns the event ID. With
// e.EndpointID it is for that endpoint only, matching or not. The deliveries
// exist only if q commits; [Hooks.Run] is woken then, which is why q is a
// [TxQuerier]. It does no network I/O.
//
// The body, {"id","type","created_at","data"} or e.Body as it is, is encoded
// once and stored once. When no endpoint matches nothing is stored, and a
// repeated ID is then not noticed. Without e.EndpointID, every call reads the
// patterns of all enabled endpoints.
//
// It returns an error wrapping [ErrInvalidEvent] for an unusable ID, type,
// data or body and for a body over [MaxBodySize], [ErrNotFound] for an unknown
// e.EndpointID, [ErrEndpointDisabled] for a disabled one (a disabled endpoint
// gets no test events either), [ErrDuplicate] when an event with e.ID is stored, and the database error otherwise.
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
	if e.ID == "" {
		e.ID = h.newID(eventPrefix)
	}
	now := h.cfg.clk.Now()
	body, err := encodeBody(&e, now)
	if err != nil {
		return "", err
	}
	endpoints, err := h.targets(ctx, q, &e)
	if err != nil {
		return "", err
	}
	if len(endpoints) == 0 {
		return e.ID, nil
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

// targets returns the endpoints that e is for.
func (h *Hooks) targets(ctx context.Context, q Querier, e *Event) ([]string, error) {
	if e.EndpointID == "" {
		out, err := h.matching(ctx, q, e.Type)
		if err != nil {
			return nil, fmt.Errorf("webhook: enqueue: %w", err)
		}
		return out, nil
	}
	var disabled int64
	err := q.QueryRowContext(ctx, h.sql("SELECT disabled_at FROM {e} WHERE id = ?"), e.EndpointID).Scan(&disabled)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, notFound("endpoint")
	case err != nil:
		return nil, fmt.Errorf("webhook: enqueue: %w", err)
	case disabled != 0:
		return nil, fail(apperr.CodeConflict, ErrEndpointDisabled, "the endpoint is disabled")
	}
	return []string{e.EndpointID}, nil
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
