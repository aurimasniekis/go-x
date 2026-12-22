package auditchain

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// ErrInvalidCursor is wrapped by the error [Store.List] returns for a
// [ListOptions.Cursor] that was not returned by List, was altered, or was
// returned for the other ordering ([ListOptions.Oldest]).
var ErrInvalidCursor = errors.New("auditchain: invalid cursor")

const (
	// DefaultListLimit is how many events [Store.List] returns when
	// [ListOptions.Limit] is not set.
	DefaultListLimit = 100
	// MaxListLimit is the most events one [Store.List] page holds.
	MaxListLimit = 1000
)

// ListOptions selects and orders a page of events for [Store.List]. Every
// filter that is set must match; the zero value lists the newest events of
// the whole chain.
type ListOptions struct {
	// Since selects events at or after this time; the zero time is no bound.
	Since time.Time
	// Until selects events before this time; the zero time is no bound.
	Until time.Time
	// Action selects one action, such as "user.login".
	Action string
	// ActionPrefix selects the actions that start with this text, such as
	// "user.". It is compared byte for byte: case matters, and "%" and "_"
	// are ordinary characters. When Action is set too, both must match.
	ActionPrefix string
	// Via selects events that arrived through this channel: the exact value
	// of the event's Meta.Via, such as "http". Actor.Via is not considered.
	Via string
	// Outcome selects one outcome.
	Outcome audit.Outcome
	// ActorID selects events by this actor's ID.
	ActorID string
	// TargetKind and TargetID select events about this target. Either may
	// be set alone.
	TargetKind, TargetID string
	// Oldest lists the oldest events first instead of the newest.
	Oldest bool
	// Limit caps the page size. 0 or less means [DefaultListLimit]; values
	// above [MaxListLimit] are lowered to it.
	Limit int
	// Cursor continues after the last event of a previous page: pass the
	// [Page.NextCursor] of that page with the same filters and ordering.
	// Empty starts at the first event.
	Cursor string
}

// Page is one page of events from [Store.List].
type Page struct {
	// Records are the events of this page, in the requested order.
	Records []Record
	// NextCursor continues after the last record. It is empty when there are
	// no more events.
	NextCursor string
}

// List returns one page of the events selected by o, newest first unless
// [ListOptions.Oldest], ordered by time and then sequence number, so the
// order is total and does not change between calls. Page through the result
// by passing [Page.NextCursor] as [ListOptions.Cursor] with the same
// filters; events appended or pruned in between neither repeat nor shuffle
// the events of later pages (an event whose time lies before the cursor's
// position is not seen by a page already passed). A cursor is opaque and
// only valid for the ordering it was returned for; it does not carry the
// filters, so changing them between pages gives unspecified (but still
// ordered) results. An unusable cursor returns an error wrapping
// [ErrInvalidCursor]. Sealed details are handled as in [Store.Query]. List
// does not verify the chain: call [Store.Verify].
func (s *Store) List(ctx context.Context, o ListOptions) (Page, error) {
	var (
		where []string
		args  []any
	)
	add := func(cond string, v any) {
		where = append(where, cond)
		args = append(args, v)
	}
	if !o.Since.IsZero() {
		add("at >= ?", sqlitedb.Millis(o.Since))
	}
	if !o.Until.IsZero() {
		add("at < ?", sqlitedb.Millis(o.Until))
	}
	if o.Action != "" {
		add("action = ?", o.Action)
	}
	if o.ActionPrefix != "" {
		add("action >= ?", o.ActionPrefix)
		if end, ok := prefixEnd(o.ActionPrefix); ok {
			add("action < ?", end)
		}
	}
	if o.Via != "" {
		add("via = ?", o.Via)
	}
	if o.Outcome != "" {
		add("outcome = ?", string(o.Outcome))
	}
	if o.ActorID != "" {
		add("actor_id = ?", o.ActorID)
	}
	if o.TargetKind != "" {
		add("target_kind = ?", o.TargetKind)
	}
	if o.TargetID != "" {
		add("target_id = ?", o.TargetID)
	}
	cmp, dir := "<", "DESC"
	if o.Oldest {
		cmp, dir = ">", "ASC"
	}
	if o.Cursor != "" {
		at, seq, err := decodeCursor(o.Cursor, o.Oldest)
		if err != nil {
			return Page{}, err
		}
		where = append(where, "(at "+cmp+" ? OR (at = ? AND seq "+cmp+" ?))")
		args = append(args, at, at, seq)
	}
	query := "SELECT " + columns + " FROM " + s.tables.Events
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY at " + dir + ", seq " + dir + " LIMIT ?"
	limit := o.Limit
	if limit <= 0 {
		limit = s.listDef
	}
	limit = min(limit, s.listMax)
	args = append(args, limit+1) // one more tells whether there is a next page
	recs, rows, err := s.scan(ctx, "auditchain.list", query, args)
	if err != nil {
		return Page{}, err
	}
	p := Page{Records: recs}
	if len(recs) > limit {
		p.Records = recs[:limit]
		last := rows[limit-1]
		p.NextCursor = encodeCursor(last.at, last.seq, o.Oldest)
	}
	return p, nil
}

// encodeCursor returns the cursor for the position (at, seq). The ordering is
// part of it so that a cursor is not used for the other direction.
func encodeCursor(at, seq int64, oldest bool) string {
	d := "n"
	if oldest {
		d = "o"
	}
	return base64.RawURLEncoding.EncodeToString([]byte("v1." + d + "." + strconv.FormatInt(at, 10) + "." + strconv.FormatInt(seq, 10)))
}

func decodeCursor(c string, oldest bool) (at, seq int64, err error) {
	bad := func() (int64, int64, error) {
		return 0, 0, fmt.Errorf("%w: not a cursor of this listing", ErrInvalidCursor)
	}
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return bad()
	}
	parts := strings.Split(string(raw), ".")
	want := "n"
	if oldest {
		want = "o"
	}
	if len(parts) != 4 || parts[0] != "v1" || parts[1] != want {
		return bad()
	}
	if at, err = strconv.ParseInt(parts[2], 10, 64); err != nil {
		return bad()
	}
	if seq, err = strconv.ParseInt(parts[3], 10, 64); err != nil || seq < 1 {
		return bad()
	}
	return at, seq, nil
}
