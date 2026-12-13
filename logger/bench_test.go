package logger_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/aurimasniekis/go-x/logger"
)

func BenchmarkHandle(b *testing.B) {
	withCtx := func() context.Context {
		return logger.WithAttrs(context.Background(), slog.String("request_id", "r1"))
	}
	plain := context.Background
	tests := []struct {
		name string
		ctx  func() context.Context
		wrap func(*slog.Logger) *slog.Logger
	}{
		{"flat", plain, func(l *slog.Logger) *slog.Logger { return l }},
		{"flat with context", withCtx, func(l *slog.Logger) *slog.Logger { return l }},
		{"grouped", plain, func(l *slog.Logger) *slog.Logger { return l.WithGroup("g") }},
		{"grouped with context", withCtx, func(l *slog.Logger) *slog.Logger { return l.With("a", 1).WithGroup("g") }},
	}
	for _, tt := range tests {
		b.Run(tt.name, func(b *testing.B) {
			l, _, err := logger.New(io.Discard, logger.Config{})
			if err != nil {
				b.Fatal(err)
			}
			l = tt.wrap(l)
			ctx := tt.ctx()
			b.ReportAllocs()
			for b.Loop() {
				l.InfoContext(ctx, "m", "k", 1)
			}
		})
	}
}
