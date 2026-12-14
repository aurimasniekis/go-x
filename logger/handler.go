package logger

import (
	"context"
	"fmt"
	"log/slog"
	"unicode/utf8"
)

// op is a deferred WithAttrs or WithGroup call, kept so that context
// attributes can be inserted before it and so stay at the top level.
type op struct {
	group string
	attrs []slog.Attr
}

// ctxHandler adds context attributes and trace IDs at the top level of every
// record, whatever groups the logger has opened.
type ctxHandler struct {
	root     slog.Handler // handler before any WithAttrs/WithGroup of the caller
	cur      slog.Handler // root with ops applied
	ops      []op
	grouped  bool
	traceIDs func(context.Context) (string, string)
	traceKey [2]string
	maxCorr  int // byte cap for string correlation values; <= 0 means none
}

// Enabled reports whether the wrapped handler handles level l.
func (h *ctxHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.cur.Enabled(ctx, l)
}

func (h *ctxHandler) extra(ctx context.Context) []slog.Attr {
	attrs := Attrs(ctx)
	if h.traceIDs != nil {
		trace, span := h.traceIDs(ctx)
		if trace != "" {
			attrs = append(attrs, slog.String(h.traceKey[0], trace))
		}
		if span != "" {
			attrs = append(attrs, slog.String(h.traceKey[1], span))
		}
	}
	if h.maxCorr > 0 {
		for i := range attrs {
			attrs[i].Value = capValue(attrs[i].Value, h.maxCorr)
		}
	}
	return attrs
}

// capValue truncates a string value to limit bytes on a UTF-8 boundary.
func capValue(v slog.Value, limit int) slog.Value {
	if v.Kind() != slog.KindString {
		return v
	}
	s := v.String()
	if len(s) <= limit {
		return v
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return slog.StringValue(s[:limit])
}

// Handle adds the context attributes at the top level and passes r on.
func (h *ctxHandler) Handle(ctx context.Context, r slog.Record) error {
	extra := h.extra(ctx)
	if len(extra) == 0 {
		return wrap(h.cur.Handle(ctx, r))
	}
	if !h.grouped {
		r = r.Clone()
		r.AddAttrs(extra...)
		return wrap(h.cur.Handle(ctx, r))
	}
	// Inside a group: rebuild the chain with the extras applied first.
	next := h.root.WithAttrs(extra)
	for _, o := range h.ops {
		if o.group != "" {
			next = next.WithGroup(o.group)
		} else {
			next = next.WithAttrs(o.attrs)
		}
	}
	return wrap(next.Handle(ctx, r))
}

func wrap(err error) error {
	if err != nil {
		return fmt.Errorf("logger: %w", err)
	}
	return nil
}

// WithAttrs returns a handler whose records carry attrs.
func (h *ctxHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	// Resolve LogValuers once, here, so a valuer is evaluated at With time
	// whether or not a group is open (the grouped path replays ops).
	attrs = resolveAttrs(attrs)
	c := *h
	c.cur = h.cur.WithAttrs(attrs)
	c.ops = append(append([]op(nil), h.ops...), op{attrs: attrs})
	return &c
}

func resolveAttrs(attrs []slog.Attr) []slog.Attr {
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = resolveAttr(a)
	}
	return out
}

func resolveAttr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	if v.Kind() == slog.KindGroup {
		g := v.Group()
		rg := make([]slog.Attr, len(g))
		for i, m := range g {
			rg[i] = resolveAttr(m)
		}
		v = slog.GroupValue(rg...)
	}
	a.Value = v
	return a
}

// WithGroup returns a handler that nests later attributes under name.
func (h *ctxHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := *h
	c.cur = h.cur.WithGroup(name)
	c.ops = append(append([]op(nil), h.ops...), op{group: name})
	c.grouped = true
	return &c
}
