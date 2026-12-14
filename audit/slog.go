package audit

import (
	"context"
	"fmt"
	"log/slog"
)

// DefaultSlogMessage is the log message [SlogSink] writes unless
// [WithSlogMessage] sets another.
const DefaultSlogMessage = "audit"

// SlogSink writes each event as one log record through a slog.Handler.
//
// By default the record's attributes are one group, "audit", whose keys are
// those of the event's JSON form (id, action, outcome, reason, actor,
// target, meta, details), and the record's time is the event's time. With
// slog.NewJSONHandler a line looks like:
//
//	{"time":"2026-01-02T03:04:05Z","level":"INFO","msg":"audit","audit":{"id":"01...","action":"user.login","outcome":"success","actor":{"kind":"user","id":"u1"}}}
//
// [WithECS] switches to Elastic Common Schema field names instead.
//
// A SlogSink writes every event whatever the handler's minimum level: an
// audit log must not lose events to a log level setting. Use a JSON
// handler: details are written with slog.Any, which other handlers may
// print with fmt rather than as JSON.
//
// The zero SlogSink discards events. A SlogSink is safe for concurrent use
// if its handler is.
type SlogSink struct {
	handler slog.Handler
	level   slog.Level
	message string
	ecs     bool
}

// SlogOption configures a [SlogSink].
type SlogOption func(*SlogSink)

// WithSlogLevel sets the level of the records. The default is
// slog.LevelInfo. It only labels the records: see [SlogSink] about levels.
func WithSlogLevel(level slog.Level) SlogOption {
	return func(s *SlogSink) { s.level = level }
}

// WithSlogMessage sets the message of the records. The default is
// [DefaultSlogMessage]; an empty msg keeps it.
func WithSlogMessage(msg string) SlogOption {
	return func(s *SlogSink) {
		if msg != "" {
			s.message = msg
		}
	}
}

// WithECS writes Elastic Common Schema (ECS) field names as flat, dotted
// keys instead of the "audit" group:
//
//	event.kind          "event"
//	event.id            ID
//	event.action        Action
//	event.outcome       "success" or "failure" (denied is a failure)
//	event.reason        Reason
//	user.id, user.name  Actor.ID, Actor.Name (service.id, service.name
//	                    for Kinds "service" and "system")
//	http.request.id     Meta.RequestID
//	client.ip           Meta.IP
//	user_agent.original Meta.UserAgent
//
// Fields ECS has no name for go under the custom "audit." prefix:
// audit.outcome ("denied", written only for that outcome), audit.actor.kind,
// audit.actor.via, audit.actor.run, audit.actor.channel,
// audit.target.kind, audit.target.id, audit.target.name,
// audit.correlation_id, audit.via and audit.details. The record's time is
// the event's time; rename it to "@timestamp" in the handler's ReplaceAttr
// if your pipeline needs that.
func WithECS() SlogOption {
	return func(s *SlogSink) { s.ecs = true }
}

// NewSlogSink returns a SlogSink that writes through logger's handler,
// including the attributes and groups added with logger.With. A nil logger
// gives a sink that discards events.
func NewSlogSink(logger *slog.Logger, opts ...SlogOption) *SlogSink {
	s := &SlogSink{message: DefaultSlogMessage}
	if logger != nil {
		s.handler = logger.Handler()
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// WriteTx is [SlogSink.Write]; a log record has no transaction, so q is
// ignored and may be nil, and the record is not undone when the caller's
// transaction rolls back. It exists so a [Tee] of a log sink and a SQL sink
// can write in a transaction.
func (s *SlogSink) WriteTx(ctx context.Context, _ Querier, e Event) error {
	return s.Write(ctx, e)
}

// Write writes e as one record and returns the handler's error, wrapped.
func (s *SlogSink) Write(ctx context.Context, e Event) error {
	if s == nil || s.handler == nil {
		return nil
	}
	msg := s.message
	if msg == "" {
		msg = DefaultSlogMessage
	}
	rec := slog.NewRecord(e.Time, s.level, msg, 0)
	if s.ecs {
		rec.AddAttrs(ecsAttrs(&e)...)
	} else {
		rec.AddAttrs(slog.Attr{Key: "audit", Value: slog.GroupValue(eventAttrs(&e)...)})
	}
	if err := s.handler.Handle(ctx, rec); err != nil {
		return fmt.Errorf("audit: slog handler: %w", err)
	}
	return nil
}

// eventAttrs mirrors the JSON form of e, leaving out empty fields.
func eventAttrs(e *Event) []slog.Attr {
	const maxAttrs = 8
	attrs := make([]slog.Attr, 0, maxAttrs)
	attrs = appendString(attrs, "id", e.ID)
	attrs = append(attrs, slog.String("action", e.Action))
	attrs = appendString(attrs, "outcome", string(e.Outcome))
	attrs = appendString(attrs, "reason", e.Reason)
	actor := appendNamed(nil, e.Actor.Kind, e.Actor.ID, e.Actor.Name)
	actor = appendString(actor, "via", e.Actor.Via)
	actor = appendString(actor, "run", e.Actor.Run)
	actor = appendString(actor, "channel", e.Actor.Channel)
	attrs = appendGroup(attrs, "actor", actor)
	attrs = appendGroup(attrs, "target", appendNamed(nil, e.Target.Kind, e.Target.ID, e.Target.Name))
	m := &e.Meta
	var meta []slog.Attr
	meta = appendString(meta, "request_id", m.RequestID)
	meta = appendString(meta, "correlation_id", m.CorrelationID)
	if m.IP.IsValid() {
		meta = append(meta, slog.String("ip", m.IP.String()))
	}
	meta = appendString(meta, "user_agent", m.UserAgent)
	meta = appendString(meta, "via", m.Via)
	attrs = appendGroup(attrs, "meta", meta)
	if len(e.Details) > 0 {
		attrs = append(attrs, slog.Any("details", e.Details))
	}
	return attrs
}

func ecsAttrs(e *Event) []slog.Attr {
	const maxAttrs = 21
	attrs := make([]slog.Attr, 0, maxAttrs)
	attrs = append(attrs, slog.String("event.kind", "event"))
	attrs = appendString(attrs, "event.id", e.ID)
	attrs = append(attrs, slog.String("event.action", e.Action))
	switch e.Outcome {
	case OutcomeSuccess:
		attrs = append(attrs, slog.String("event.outcome", "success"))
	case OutcomeFailure:
		attrs = append(attrs, slog.String("event.outcome", "failure"))
	case OutcomeDenied:
		attrs = append(attrs, slog.String("event.outcome", "failure"), slog.String("audit.outcome", string(OutcomeDenied)))
	default:
		attrs = appendString(attrs, "audit.outcome", string(e.Outcome))
	}
	attrs = appendString(attrs, "event.reason", e.Reason)
	attrs = appendString(attrs, "audit.actor.kind", e.Actor.Kind)
	actorKey := "user"
	if e.Actor.Kind == KindService || e.Actor.Kind == KindSystem {
		actorKey = "service"
	}
	attrs = appendString(attrs, actorKey+".id", e.Actor.ID)
	attrs = appendString(attrs, actorKey+".name", e.Actor.Name)
	attrs = appendString(attrs, "audit.actor.via", e.Actor.Via)
	attrs = appendString(attrs, "audit.actor.run", e.Actor.Run)
	attrs = appendString(attrs, "audit.actor.channel", e.Actor.Channel)
	attrs = appendString(attrs, "audit.target.kind", e.Target.Kind)
	attrs = appendString(attrs, "audit.target.id", e.Target.ID)
	attrs = appendString(attrs, "audit.target.name", e.Target.Name)
	attrs = appendString(attrs, "http.request.id", e.Meta.RequestID)
	attrs = appendString(attrs, "audit.correlation_id", e.Meta.CorrelationID)
	if e.Meta.IP.IsValid() {
		attrs = append(attrs, slog.String("client.ip", e.Meta.IP.String()))
	}
	attrs = appendString(attrs, "user_agent.original", e.Meta.UserAgent)
	attrs = appendString(attrs, "audit.via", e.Meta.Via)
	if len(e.Details) > 0 {
		attrs = append(attrs, slog.Any("audit.details", e.Details))
	}
	return attrs
}

func appendString(attrs []slog.Attr, key, value string) []slog.Attr {
	if value == "" {
		return attrs
	}
	return append(attrs, slog.String(key, value))
}

func appendNamed(attrs []slog.Attr, kind, id, name string) []slog.Attr {
	attrs = appendString(attrs, "kind", kind)
	attrs = appendString(attrs, "id", id)
	return appendString(attrs, "name", name)
}

func appendGroup(attrs []slog.Attr, key string, members []slog.Attr) []slog.Attr {
	if len(members) == 0 {
		return attrs
	}
	return append(attrs, slog.Attr{Key: key, Value: slog.GroupValue(members...)})
}
