package audit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"time"

	"github.com/aurimasniekis/go-x/audit"
)

// exampleNow is a fixed clock so the examples print the same output on
// every run; leave WithNow out in real code.
func exampleNow() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

// Record an action with a Recorder. The Recorder fills the ID, time,
// outcome and actor; here the events go to a MemorySink, as in a test.
func Example() {
	sink := &audit.MemorySink{}
	rec := audit.New(sink, audit.WithNow(exampleNow))

	ctx := audit.WithActor(context.Background(), audit.Actor{Kind: audit.KindUser, ID: "u-1", Name: "alice"})
	err := rec.Record(ctx, audit.Event{
		Action:  "project.rename",
		Target:  audit.Target{Kind: "project", ID: "p-7"},
		Details: map[string]any{"from": "draft", "to": "final"},
	})
	if err != nil {
		fmt.Println("audit failed:", err)
		return
	}

	e := sink.Events()[0]
	fmt.Println(e.Action, e.Outcome, e.Actor.Name, e.Target.ID, e.Time.Format(time.RFC3339))
	fmt.Println("ULID ID:", len(e.ID) == 26)
	// Output:
	// project.rename success alice p-7 2026-01-02T03:04:05Z
	// ULID ID: true
}

// Middleware puts the actor and request metadata on the context once;
// every event recorded under that context carries them.
func ExampleWithMeta() {
	sink := &audit.MemorySink{}
	rec := audit.New(sink)

	ctx := context.Background()
	// First a request ID middleware runs,
	ctx = audit.WithMeta(ctx, audit.Meta{RequestID: "req-1", Via: "http"})
	// then a client address middleware adds to what is already there,
	ctx = audit.WithMeta(ctx, audit.Meta{IP: netip.MustParseAddr("203.0.113.9"), UserAgent: "example/1.0"})
	// and authentication sets the actor.
	ctx = audit.WithActor(ctx, audit.Actor{Kind: audit.KindToken, ID: "tok-3"})

	_ = rec.Record(ctx, audit.Event{Action: "secret.read", Target: audit.Target{Kind: "secret", ID: "s-1"}})

	e := sink.Events()[0]
	fmt.Println(e.Actor.Kind, e.Actor.ID)
	fmt.Println(e.Meta.RequestID, e.Meta.Via, e.Meta.IP, e.Meta.UserAgent)
	// Output:
	// token tok-3
	// req-1 http 203.0.113.9 example/1.0
}

// Record a refused action with OutcomeDenied and a short reason. Without an
// actor on the context, the event is attributed to an anonymous actor.
func ExampleRecorder_Record_denied() {
	sink := &audit.MemorySink{}
	rec := audit.New(sink)

	_ = rec.Record(context.Background(), audit.Event{
		Action:  "user.login",
		Outcome: audit.OutcomeDenied,
		Reason:  "rate_limited",
		Details: map[string]any{"username": "bob"},
	})

	e := sink.Events()[0]
	fmt.Println(e.Outcome, e.Reason, e.Actor.Kind)
	// Output: denied rate_limited anonymous
}

// Invalid events are refused with ErrInvalidEvent before any sink sees
// them.
func ExampleErrInvalidEvent() {
	rec := audit.New(&audit.MemorySink{})
	err := rec.Record(context.Background(), audit.Event{Action: "user login"})
	fmt.Println(errors.Is(err, audit.ErrInvalidEvent))
	fmt.Println(err)
	// Output:
	// true
	// audit: invalid event: action "user login" contains a space, control or invalid character
}

// Emit never returns an error, so its method value fits the audit hooks of
// other libraries. Failures go to the logger given with WithLogger.
func ExampleRecorder_Emit() {
	failing := audit.SinkFunc(func(context.Context, audit.Event) error { return errors.New("disk full") })
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{} // keep the example output stable
			}
			return a
		},
	}))
	rec := audit.New(failing, audit.WithLogger(logger))

	// notify stands for a library that calls a hook of this type.
	notify := func(hook func(context.Context, audit.Event)) {
		hook(context.Background(), audit.Event{Action: "session.revoke"})
	}
	notify(rec.Emit)
	// Output:
	// level=ERROR msg="audit: event not recorded" action=session.revoke error="audit: write session.revoke event: disk full"
}

// Prepare completes and checks an event without writing it, so you can
// store it yourself, for example in the database transaction of the change
// it describes.
func ExampleRecorder_Prepare() {
	rec := audit.New(nil,
		audit.WithNow(exampleNow),
		audit.WithNewID(func(time.Time) string { return "evt-1" }),
	)
	ctx := audit.WithActor(context.Background(), audit.Actor{Kind: audit.KindSystem, ID: "cleanup"})

	e, err := rec.Prepare(ctx, audit.Event{Action: "session.purge", Details: map[string]any{"count": 12}})
	if err != nil {
		fmt.Println(err)
		return
	}
	// In real code: insert e in the same transaction as the purge.
	b, _ := json.Marshal(e)
	fmt.Println(string(b))
	// Output:
	// {"id":"evt-1","time":"2026-01-02T03:04:05Z","action":"session.purge","outcome":"success","actor":{"kind":"system","id":"cleanup"},"details":{"count":12}}
}

// Mask sensitive details before they are written. The filter gets a copy
// of the details, so the caller's map is never changed.
func ExampleWithDetailsFilter() {
	sink := &audit.MemorySink{}
	rec := audit.New(sink, audit.WithDetailsFilter(func(_ context.Context, d map[string]any) map[string]any {
		if _, ok := d["password"]; ok {
			d["password"] = "[REDACTED]"
		}
		return d
	}))

	_ = rec.Record(context.Background(), audit.Event{
		Action:  "user.password_reset",
		Details: map[string]any{"password": "hunter2", "method": "email"},
	})
	fmt.Println(sink.Events()[0].Details)
	// Output: map[method:email password:[REDACTED]]
}

// Write events as JSON log lines. The record's time is the event's time,
// and the "audit" group has the same keys as the event's JSON form.
func ExampleNewSlogSink() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	rec := audit.New(audit.NewSlogSink(logger),
		audit.WithNow(exampleNow),
		audit.WithNewID(func(time.Time) string { return "evt-1" }),
	)
	ctx := audit.WithActor(context.Background(), audit.Actor{Kind: audit.KindUser, ID: "u-1"})

	_ = rec.Record(ctx, audit.Event{Action: "user.login"})
	// Output:
	// {"time":"2026-01-02T03:04:05Z","level":"INFO","msg":"audit","audit":{"id":"evt-1","action":"user.login","outcome":"success","actor":{"kind":"user","id":"u-1"}}}
}

// WithECS writes Elastic Common Schema field names. A denied action is an
// ECS failure; audit.outcome keeps the finer outcome.
func ExampleWithECS() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	rec := audit.New(audit.NewSlogSink(logger, audit.WithECS()),
		audit.WithNow(exampleNow),
		audit.WithNewID(func(time.Time) string { return "evt-2" }),
	)
	ctx := audit.WithActor(context.Background(), audit.Actor{Kind: audit.KindUser, ID: "u-1"})
	ctx = audit.WithMeta(ctx, audit.Meta{RequestID: "req-1", IP: netip.MustParseAddr("192.0.2.4")})

	_ = rec.Record(ctx, audit.Event{Action: "project.delete", Outcome: audit.OutcomeDenied, Reason: "not_owner"})
	// Output:
	// {"time":"2026-01-02T03:04:05Z","level":"INFO","msg":"audit","event.kind":"event","event.id":"evt-2","event.action":"project.delete","event.outcome":"failure","audit.outcome":"denied","event.reason":"not_owner","audit.actor.kind":"user","user.id":"u-1","http.request.id":"req-1","client.ip":"192.0.2.4"}
}

// Tee sends every event to several sinks, such as a log and a database.
func ExampleRecorder_RecordTx() {
	// A real caller passes its *sql.Tx; MemorySink has no transaction and
	// accepts a nil Querier.
	var sink audit.MemorySink
	rec := audit.New(&sink)
	actor := audit.Actor{Kind: audit.KindUser, ID: "u1", Via: "oauth", Run: "run-7", Channel: "ops"}
	ctx := audit.WithActor(context.Background(), actor)
	if err := rec.RecordTx(ctx, nil, audit.Event{Action: "project.delete"}); err != nil {
		fmt.Println(err)
		return
	}
	e := sink.Events()[0]
	fmt.Println(e.Action, e.Actor.Run, e.Actor.Channel)

	// A sink that only implements Write cannot take part in a transaction.
	plain := audit.New(audit.SinkFunc(func(context.Context, audit.Event) error { return nil }))
	err := plain.RecordTx(ctx, nil, audit.Event{Action: "project.delete"})
	fmt.Println(errors.Is(err, audit.ErrTxUnsupported))
	// Output:
	// project.delete run-7 ops
	// true
}

func ExampleTee() {
	first, second := &audit.MemorySink{}, &audit.MemorySink{}
	rec := audit.New(audit.Tee(first, second))

	_ = rec.Record(context.Background(), audit.Event{Action: "config.update"})
	fmt.Println(first.Len(), second.Len())
	// Output: 1 1
}

// SinkFunc turns a function into a Sink, for example to store events with
// your own database code.
func ExampleSinkFunc() {
	var stored []string
	sink := audit.SinkFunc(func(_ context.Context, e audit.Event) error {
		stored = append(stored, e.Action+" by "+e.Actor.Kind)
		return nil
	})

	_ = audit.New(sink).Record(context.Background(), audit.Event{Action: "backup.start", Actor: audit.Actor{Kind: audit.KindSystem}})
	fmt.Println(stored)
	// Output: [backup.start by system]
}
