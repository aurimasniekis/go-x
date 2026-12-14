package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/ulid"
)

// ErrInvalidEvent is returned (wrapped) by [Recorder.Prepare] and
// [Recorder.Record] for an event without an action, with an action that
// contains spaces or control characters, with an unknown outcome, with a
// time before 1970 or after the year 10889 (the range of a ULID), or with
// details that do not encode as JSON.
var ErrInvalidEvent = errors.New("audit: invalid event")

// DefaultMaxDetailsBytes is the default limit on the JSON size of
// [Event.Details]; see [WithMaxDetailsBytes].
const DefaultMaxDetailsBytes = 8 << 10

// DefaultMaxFieldBytes is the default limit on the size of each text field
// of an event other than Details; see [WithMaxFieldBytes].
const DefaultMaxFieldBytes = 1 << 10

// TruncatedKey is the only key of the details a [Recorder] writes in place
// of details that were too large (see [WithMaxDetailsBytes]); its value is
// the size of the original JSON in bytes. The Recorder rejects any event
// whose details contain this key at the top level, so a consumer can rely
// on it: details with this key are always the marker.
const TruncatedKey = "_audit_truncated"

// Recorder completes events and hands them to a [Sink]. It is the hook
// application code calls: record the outcome of an action with
// [Recorder.Record], or fire and forget with [Recorder.Emit].
//
// Before writing, a Recorder fills the blanks of an event (see
// [Recorder.Prepare]): an ID, the time, the outcome, the actor and request
// metadata from the context. It bounds and filters the details and rejects
// invalid events with [ErrInvalidEvent].
//
// The zero Recorder is ready to use and discards every event after checking
// it. Record and Emit on a nil *Recorder do nothing. A Recorder is safe for
// concurrent use (if its sink is) and must not be copied after first use.
type Recorder struct {
	sink       Sink
	now        func() time.Time
	newID      func(time.Time) string
	filter     func(context.Context, map[string]any) map[string]any
	logger     *slog.Logger
	maxDetails int
	maxField   int

	ids ulid.Generator
}

// Option configures a [Recorder].
type Option func(*Recorder)

// WithNow sets the clock that times events whose Time is zero. The default
// is time.Now. A nil now keeps the default.
func WithNow(now func() time.Time) Option {
	return func(r *Recorder) {
		if now != nil {
			r.now = now
		}
	}
}

// WithNewID sets the function that creates an ID for events without one;
// it gets the event's time. The default is a ULID for that time, from a
// monotonic generator owned by the Recorder. A nil newID keeps the default.
func WithNewID(newID func(t time.Time) string) Option {
	return func(r *Recorder) {
		if newID != nil {
			r.newID = newID
		}
	}
}

// WithMaxDetailsBytes limits the JSON size of an event's details. Details
// that encode to more than n bytes are replaced by
// {"_audit_truncated": <size>} (see [TruncatedKey]), so an oversized
// payload never fails the action it describes. The Recorder rejects details
// that use that key themselves, so the marker is unambiguous. The default is
// [DefaultMaxDetailsBytes]; n < 0 removes the limit and n == 0 keeps the
// default.
func WithMaxDetailsBytes(n int) Option {
	return func(r *Recorder) {
		if n != 0 {
			r.maxDetails = n
		}
	}
}

// WithMaxFieldBytes limits the size in bytes of each text field of an event
// except Details: Reason, the fields of Actor, Target and Meta. Longer
// values are cut at a character boundary, so a header copied into Meta
// cannot bloat the record or fail the action. An action longer than the
// limit is invalid (see [ErrInvalidEvent]). The default is
// [DefaultMaxFieldBytes]; n < 0 removes the limit and n == 0 keeps the
// default.
func WithMaxFieldBytes(n int) Option {
	return func(r *Recorder) {
		if n != 0 {
			r.maxField = n
		}
	}
}

// WithDetailsFilter sets a function that rewrites every event's details
// before they are measured and written, for example to mask secrets. It
// gets a deep copy of the event's details (nested maps and slices of the
// types encoding/json decodes to, never nil) and may change and
// return it, or return another map; returning nil or an empty map drops
// the details. A nil filter means none, the default.
func WithDetailsFilter(filter func(ctx context.Context, details map[string]any) map[string]any) Option {
	return func(r *Recorder) { r.filter = filter }
}

// WithLogger sets the logger [Recorder.Emit] reports failures to, at
// error level. Without one (the default), Emit drops failures silently.
func WithLogger(logger *slog.Logger) Option {
	return func(r *Recorder) { r.logger = logger }
}

// New returns a Recorder that writes to sink. A nil sink discards every
// event (after checking it). Options are applied in order.
func New(sink Sink, opts ...Option) *Recorder {
	r := &Recorder{sink: sink}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Record completes e (see [Recorder.Prepare]) and writes it to the sink.
// It returns an error wrapping [ErrInvalidEvent] for an invalid event, or
// the sink's error, wrapped. Call it in the code path of the action, after
// the outcome is known, and decide whether a failed write fails the
// action: for actions that must not happen unaudited, it should.
//
// The sink gets the context's values but not its cancellation or deadline
// (see [context.WithoutCancel]): an event recorded after the client
// disconnected, such as a failed or denied request, is still written. A
// sink that needs a time limit sets its own.
func (r *Recorder) Record(ctx context.Context, e Event) error {
	if r == nil {
		return nil
	}
	ev, err := r.Prepare(ctx, e)
	if err != nil {
		return err
	}
	if r.sink == nil {
		return nil
	}
	// A canceled request must not lose the record of what happened to it.
	if err := r.sink.Write(context.WithoutCancel(ctx), ev); err != nil {
		return fmt.Errorf("audit: write %s event: %w", ev.Action, err)
	}
	return nil
}

// RecordTx is [Recorder.Record] that writes in the caller's SQL transaction:
// it completes e (see [Recorder.Prepare]) and calls WriteTx on the sink with
// q, so the event commits or rolls back with the transaction. The sink gets
// the context's values but not its cancellation, as in Record. RecordTx
// never begins, commits or rolls back q.
//
// It returns an error wrapping [ErrInvalidEvent] for an invalid event,
// [ErrTxUnsupported] when the sink does not implement [TxSink], or the
// sink's error, wrapped. A Recorder without a sink discards the event and
// returns nil, as Record does. A nil *Recorder does nothing.
func (r *Recorder) RecordTx(ctx context.Context, q Querier, e Event) error {
	if r == nil {
		return nil
	}
	ev, err := r.Prepare(ctx, e)
	if err != nil {
		return err
	}
	if r.sink == nil {
		return nil
	}
	ts, ok := r.sink.(TxSink)
	if !ok {
		return ErrTxUnsupported
	}
	if err := ts.WriteTx(context.WithoutCancel(ctx), q, ev); err != nil {
		return fmt.Errorf("audit: write %s event: %w", ev.Action, err)
	}
	return nil
}

// Emit is [Recorder.Record] without an error result: a failure is logged to
// the logger set by [WithLogger], or dropped. The method value rec.Emit
// fits hooks of type func(context.Context, audit.Event).
func (r *Recorder) Emit(ctx context.Context, e Event) {
	if r == nil {
		return
	}
	if err := r.Record(ctx, e); err != nil && r.logger != nil {
		r.logger.LogAttrs(ctx, slog.LevelError, "audit: event not recorded",
			slog.String("action", e.Action), slog.Any("error", err))
	}
}

// Prepare returns e completed and checked as [Recorder.Record] would write
// it, without writing it. Use it to store an event yourself, for example in
// the database transaction of the change it describes.
//
// Prepare sets, when empty: Time (the clock, see [WithNow]), ID (see
// [WithNewID]), Outcome ([OutcomeSuccess]), Actor (the context's, see
// [WithActor], else Actor{Kind: KindAnonymous}) and each Meta field (from
// the context, see [WithMeta]). It converts Time to UTC, deep-copies Details,
// passes them through the filter (see [WithDetailsFilter]) and replaces
// oversized ones (see [WithMaxDetailsBytes]); empty details become nil.
//
// It returns an error wrapping [ErrInvalidEvent] when the action is empty
// or contains spaces or control characters, the outcome is not one of the
// Outcome constants, the time is before 1970 or after the year 10889, or the
// details do not encode as JSON.
func (r *Recorder) Prepare(ctx context.Context, e Event) (Event, error) {
	if r == nil {
		r = &Recorder{}
	}
	if err := checkAction(e.Action); err != nil {
		return Event{}, err
	}
	fieldLimit := r.maxField
	if fieldLimit == 0 {
		fieldLimit = DefaultMaxFieldBytes
	}
	if fieldLimit > 0 && len(e.Action) > fieldLimit {
		return Event{}, fmt.Errorf("%w: action is longer than %d bytes", ErrInvalidEvent, fieldLimit)
	}
	if e.Outcome == "" {
		e.Outcome = OutcomeSuccess
	} else if !e.Outcome.Valid() {
		return Event{}, fmt.Errorf("%w: unknown outcome %q", ErrInvalidEvent, e.Outcome)
	}
	if e.Time.IsZero() {
		e.Time = r.clock()
	}
	e.Time = e.Time.UTC()
	if e.Time.Before(time.Unix(0, 0)) || e.Time.After(maxTime()) {
		return Event{}, fmt.Errorf("%w: time %s is outside 1970 to 10889", ErrInvalidEvent, e.Time.Format(time.RFC3339))
	}
	if e.ID == "" {
		e.ID = r.id(e.Time)
	}
	if e.Actor.IsZero() {
		if a, ok := ActorFrom(ctx); ok && !a.IsZero() {
			e.Actor = a
		} else {
			e.Actor = Actor{Kind: KindAnonymous}
		}
	}
	e.Meta = e.Meta.merge(MetaFrom(ctx))
	if fieldLimit > 0 {
		e.capFields(fieldLimit)
	}
	if err := r.details(ctx, &e); err != nil {
		return Event{}, err
	}
	return e, nil
}

// capFields cuts every text field except Action and Details to n bytes.
func (e *Event) capFields(n int) {
	for _, p := range []*string{
		&e.Reason,
		&e.Actor.Kind, &e.Actor.ID, &e.Actor.Name, &e.Actor.Via, &e.Actor.Run, &e.Actor.Channel,
		&e.Target.Kind, &e.Target.ID, &e.Target.Name,
		&e.Meta.RequestID, &e.Meta.CorrelationID, &e.Meta.UserAgent, &e.Meta.Via,
	} {
		*p = capString(*p, n)
	}
}

// capString cuts s to at most n bytes without splitting a UTF-8 sequence.
func capString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// maxTime is the latest time a ULID can hold: 2^48-1 milliseconds after
// the Unix epoch.
func maxTime() time.Time { return time.UnixMilli(1<<48 - 1).Add(time.Millisecond - 1) }

func (r *Recorder) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Recorder) id(t time.Time) string {
	if r.newID != nil {
		return r.newID(t)
	}
	return r.ids.NewAt(t).String()
}

// details replaces e.Details with a filtered, bounded copy, or nil.
func (r *Recorder) details(ctx context.Context, e *Event) error {
	if _, ok := e.Details[TruncatedKey]; ok {
		return fmt.Errorf("%w: details use the reserved key %q", ErrInvalidEvent, TruncatedKey)
	}
	d, err := cloneMap(e.Details)
	if err != nil {
		return fmt.Errorf("%w: details: %w", ErrInvalidEvent, err)
	}
	e.Details = nil
	if r.filter != nil {
		if d == nil {
			d = map[string]any{}
		}
		d = r.filter(ctx, d)
	}
	if len(d) == 0 {
		return nil
	}
	if _, ok := d[TruncatedKey]; ok {
		return fmt.Errorf("%w: details use the reserved key %q", ErrInvalidEvent, TruncatedKey)
	}
	b, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("%w: details: %w", ErrInvalidEvent, err)
	}
	limit := r.maxDetails
	if limit == 0 {
		limit = DefaultMaxDetailsBytes
	}
	if limit > 0 && len(b) > limit {
		d = map[string]any{TruncatedKey: len(b)}
	}
	e.Details = d
	return nil
}

// cloneMap copies m, descending into nested map[string]any and []any
// values, so a filter that changes them in place cannot reach the caller's
// data. Other values are shared.
// A map or slice that contains itself, directly or through other values,
// is refused with an error instead of recursing forever.
func cloneMap(m map[string]any) (map[string]any, error) {
	return cloneMapIn(m, map[visit]bool{})
}

// visit identifies a map or slice that is being copied.
type visit struct {
	ptr uintptr
	len int
}

var errCycle = errors.New("contains itself")

func cloneMapIn(m map[string]any, active map[visit]bool) (map[string]any, error) {
	if m == nil {
		return map[string]any(nil), error(nil)
	}
	k := visit{reflect.ValueOf(m).Pointer(), len(m)}
	if active[k] {
		return nil, errCycle
	}
	active[k] = true
	defer delete(active, k)
	c := make(map[string]any, len(m))
	for key, v := range m {
		cv, err := cloneValue(v, active)
		if err != nil {
			return nil, err
		}
		c[key] = cv
	}
	return c, nil
}

func cloneValue(v any, active map[visit]bool) (any, error) {
	switch v := v.(type) {
	case map[string]any:
		return cloneMapIn(v, active)
	case []any:
		if v == nil {
			return []any(nil), nil
		}
		if len(v) > 0 {
			k := visit{reflect.ValueOf(v).Pointer(), len(v)}
			if active[k] {
				return nil, errCycle
			}
			active[k] = true
			defer delete(active, k)
		}
		c := make([]any, len(v))
		for i, x := range v {
			cx, err := cloneValue(x, active)
			if err != nil {
				return nil, err
			}
			c[i] = cx
		}
		return c, nil
	default:
		return v, nil
	}
}

func checkAction(action string) error {
	if action == "" {
		return fmt.Errorf("%w: action is empty", ErrInvalidEvent)
	}
	if i := strings.IndexFunc(action, func(c rune) bool {
		return unicode.IsSpace(c) || unicode.IsControl(c) || c == unicode.ReplacementChar
	}); i >= 0 {
		return fmt.Errorf("%w: action %q contains a space, control or invalid character", ErrInvalidEvent, action)
	}
	return nil
}
