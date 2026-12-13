package logger

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/aurimasniekis/go-x/redact"
)

// Config selects the level and output format. The zero value means level
// "info" and format "json". Both are plain strings so they can be filled
// from flags or environment variables.
type Config struct {
	// Level is a name accepted by [ParseLevel]. Empty means "info".
	Level string
	// Format is "json" or "text", ignoring case. Empty means "json".
	Format string
}

// Option customizes [New].
type Option func(*settings)

type settings struct {
	service, version string
	ecs              bool
	traceIDs         func(context.Context) (string, string)
	replace          func([]string, slog.Attr) slog.Attr
	redactor         *redact.Redactor
	errorKey         string
	lenient          bool
	maxCorr          int
}

// WithErrorKey sets the key under which the top-level "error" attribute made
// by [Err] is written, for example "error.message". It overrides the name
// chosen by [WithECS]. It runs after [WithReplaceAttr]; attributes inside
// groups keep their key. An empty key keeps the default.
func WithErrorKey(key string) Option {
	return func(s *settings) { s.errorKey = key }
}

// WithLenientLevel makes [New] treat an unknown [Config.Level] as "info"
// (see [ParseLevelLenient]) instead of returning [ErrInvalidLevel].
func WithLenientLevel() Option {
	return func(s *settings) { s.lenient = true }
}

// WithMaxCorrelationLen caps the byte length of string values that [New]'s
// handler adds from [WithAttrs] and [WithTraceIDs] at n bytes, cutting on a
// UTF-8 boundary so the result stays valid. Values that are not strings and
// attributes added with a logger's own With or log call are not changed. An n
// of zero or less means no cap, which is the default.
func WithMaxCorrelationLen(n int) Option {
	return func(s *settings) { s.maxCorr = n }
}

// WithService adds the service name and version to every record as the
// attributes "service" and "version" ("service.name" and "service.version"
// with [WithECS]). An empty value is omitted.
func WithService(name, version string) Option {
	return func(s *settings) { s.service, s.version = name, version }
}

// WithECS renames the built-in keys to Elastic Common Schema names:
// "time" becomes "@timestamp", "level" becomes "log.level" (lower case),
// "msg" becomes "message", "error" becomes "error.message", and trace IDs
// from [WithTraceIDs] become "trace.id" and "span.id". Only top-level
// attributes are renamed.
func WithECS() Option {
	return func(s *settings) { s.ecs = true }
}

// WithTraceIDs adds the trace and span IDs returned by fn for a record's
// context, as "trace_id" and "span_id" ("trace.id" and "span.id" with
// [WithECS]). Empty IDs are omitted. fn is called for every record that is
// logged, so it must be fast and safe for concurrent use. With
// OpenTelemetry, read the IDs from trace.SpanContextFromContext.
func WithTraceIDs(fn func(ctx context.Context) (trace, span string)) Option {
	return func(s *settings) { s.traceIDs = fn }
}

// WithRedactor masks secrets in every attribute and in the message with r (see
// [redact.Redactor.ReplaceAttr]). It runs before [WithReplaceAttr] and before
// the [WithECS] renaming, so later stages never see the secret. A nil r
// disables it.
func WithRedactor(r *redact.Redactor) Option {
	return func(s *settings) { s.redactor = r }
}

// WithReplaceAttr sets a function that rewrites or drops every attribute
// before it is written, with the semantics of [slog.HandlerOptions.ReplaceAttr].
// It runs before the [WithECS] renaming, so it sees the standard keys. Use it
// for redaction: return a slog.Attr with an empty key to drop the attribute.
func WithReplaceAttr(fn func(groups []string, a slog.Attr) slog.Attr) Option {
	return func(s *settings) { s.replace = fn }
}

// New builds a logger that writes to w and the level variable that controls
// it; changing the variable (SetLevel) changes the logger at run time.
//
// A nil w discards output. The returned logger is a [slog.Logger] around a
// JSON or text handler wrapped to add the attributes stored with
// [WithAttrs]. It returns an error wrapping [ErrInvalidLevel] or
// [ErrInvalidFormat] for a bad cfg. New does not touch [slog.SetDefault].
func New(w io.Writer, cfg Config, opts ...Option) (*slog.Logger, *slog.LevelVar, error) {
	var s settings
	for _, o := range opts {
		if o != nil {
			o(&s)
		}
	}
	lvl, err := ParseLevel(cfg.Level)
	if err != nil {
		if !s.lenient {
			return nil, nil, err
		}
		lvl = slog.LevelInfo
	}
	if w == nil {
		w = io.Discard
	}
	levelVar := new(slog.LevelVar)
	levelVar.Set(lvl)

	ho := &slog.HandlerOptions{Level: levelVar, ReplaceAttr: s.replaceAttr()}
	var base slog.Handler
	switch strings.ToLower(strings.TrimSpace(cfg.Format)) {
	case "", "json":
		base = slog.NewJSONHandler(w, ho)
	case "text":
		base = slog.NewTextHandler(w, ho)
	default:
		return nil, nil, fmt.Errorf("%w: %q (want json or text)", ErrInvalidFormat, cfg.Format)
	}

	var identity []slog.Attr
	svcKey, verKey := "service", "version"
	traceKey := [2]string{"trace_id", "span_id"}
	if s.ecs {
		svcKey, verKey = "service.name", "service.version"
		traceKey = [2]string{"trace.id", "span.id"}
	}
	if s.service != "" {
		identity = append(identity, slog.String(svcKey, s.service))
	}
	if s.version != "" {
		identity = append(identity, slog.String(verKey, s.version))
	}
	if len(identity) > 0 {
		base = base.WithAttrs(identity)
	}
	h := &ctxHandler{root: base, cur: base, traceIDs: s.traceIDs, traceKey: traceKey, maxCorr: s.maxCorr}
	return slog.New(h), levelVar, nil
}

func (s *settings) replaceAttr() func([]string, slog.Attr) slog.Attr {
	if s.replace == nil && !s.ecs && s.redactor == nil && s.errorKey == "" {
		return nil
	}
	return func(groups []string, a slog.Attr) slog.Attr {
		if s.redactor != nil {
			a = s.redactor.ReplaceAttr(groups, a)
		}
		if s.replace != nil {
			a = s.replace(groups, a)
			if a.Key == "" {
				return a
			}
		}
		if len(groups) > 0 {
			return a
		}
		if s.errorKey != "" && a.Key == "error" {
			a.Key = s.errorKey
			return a
		}
		if !s.ecs {
			return a
		}
		switch a.Key {
		case slog.TimeKey:
			a.Key = "@timestamp"
		case slog.LevelKey:
			a.Key = "log.level"
			if l, ok := a.Value.Any().(slog.Level); ok {
				a.Value = slog.StringValue(strings.ToLower(l.String()))
			}
		case slog.MessageKey:
			a.Key = "message"
		case "error":
			a.Key = "error.message"
		}
		return a
	}
}

// Discard returns a logger that drops every record. It is cheap and safe for
// tests and for code that must have a non-nil logger.
func Discard() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

// Err returns the attribute "error" holding err.Error(), or a nil value when
// err is nil. It never panics.
func Err(err error) slog.Attr {
	if err == nil {
		return slog.Any("error", nil)
	}
	return slog.String("error", err.Error())
}
