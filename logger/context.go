package logger

import (
	"context"
	"log/slog"
)

type attrsKey struct{}

// WithAttrs returns a copy of ctx that carries attrs in addition to the ones
// already stored. An attribute whose key is already present replaces the
// earlier one, so a later stage can overwrite, for example, a job name.
// Empty attributes are ignored. The parent context is not modified.
func WithAttrs(ctx context.Context, attrs ...slog.Attr) context.Context {
	old := Attrs(ctx)
	merged := make([]slog.Attr, len(old), len(old)+len(attrs))
	copy(merged, old)
	for _, a := range attrs {
		if a.Equal(slog.Attr{}) {
			continue
		}
		replaced := false
		for i := range merged {
			if merged[i].Key == a.Key {
				merged[i] = a
				replaced = true
				break
			}
		}
		if !replaced {
			merged = append(merged, a)
		}
	}
	return context.WithValue(ctx, attrsKey{}, merged)
}

// Attrs returns the attributes stored in ctx by [WithAttrs], oldest first. The
// result is a copy; it is nil when there are none.
func Attrs(ctx context.Context) []slog.Attr {
	v, _ := ctx.Value(attrsKey{}).([]slog.Attr)
	if len(v) == 0 {
		return nil
	}
	return append([]slog.Attr(nil), v...)
}
