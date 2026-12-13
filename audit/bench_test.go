package audit_test

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
)

func benchEvent() audit.Event {
	return audit.Event{
		Action:  "project.update",
		Target:  audit.Target{Kind: "project", ID: "p1"},
		Details: map[string]any{"field": "name", "from": "old", "to": "new"},
	}
}

func benchContext(ctx context.Context) context.Context {
	ctx = audit.WithActor(ctx, audit.Actor{Kind: audit.KindUser, ID: "u1"})
	return audit.WithMeta(ctx, audit.Meta{RequestID: "r1", IP: netip.MustParseAddr("192.0.2.1")})
}

func BenchmarkRecordDiscard(b *testing.B) {
	r := audit.New(audit.SinkFunc(func(context.Context, audit.Event) error { return nil }))
	ctx := benchContext(b.Context())
	ev := benchEvent()
	for b.Loop() {
		if err := r.Record(ctx, ev); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRecordSlogJSON(b *testing.B) {
	//nolint:sloglint // the benchmark measures JSON encoding, which DiscardHandler skips
	r := audit.New(audit.NewSlogSink(slog.New(slog.NewJSONHandler(io.Discard, nil))))
	ctx := benchContext(b.Context())
	ev := benchEvent()
	for b.Loop() {
		if err := r.Record(ctx, ev); err != nil {
			b.Fatal(err)
		}
	}
}
