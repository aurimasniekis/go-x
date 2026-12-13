package audit_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/ulid"
)

func fixedNow() time.Time { return time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC) }

func TestPrepare(t *testing.T) {
	t.Parallel()
	local := time.FixedZone("plus3", 3*60*60)
	ctxActor := audit.Actor{Kind: audit.KindUser, ID: "u1", Name: "alice"}
	ctxMeta := audit.Meta{RequestID: "r1", IP: netip.MustParseAddr("192.0.2.1"), Via: "http"}
	tests := []struct {
		name string
		ctx  func(context.Context) context.Context
		in   audit.Event
		want audit.Event
	}{
		{
			name: "defaults without context",
			in:   audit.Event{Action: "user.login"},
			want: audit.Event{
				ID: "id-1", Time: fixedNow(), Action: "user.login", Outcome: audit.OutcomeSuccess,
				Actor: audit.Actor{Kind: audit.KindAnonymous},
			},
		},
		{
			name: "actor and meta from context",
			ctx: func(ctx context.Context) context.Context {
				return audit.WithMeta(audit.WithActor(ctx, ctxActor), ctxMeta)
			},
			in: audit.Event{Action: "user.login", Outcome: audit.OutcomeFailure, Reason: "bad_password"},
			want: audit.Event{
				ID: "id-1", Time: fixedNow(), Action: "user.login", Outcome: audit.OutcomeFailure,
				Reason: "bad_password", Actor: ctxActor, Meta: ctxMeta,
			},
		},
		{
			name: "event fields win over context",
			ctx: func(ctx context.Context) context.Context {
				return audit.WithMeta(audit.WithActor(ctx, ctxActor), ctxMeta)
			},
			in: audit.Event{
				ID: "own", Time: time.Date(2026, 1, 1, 3, 0, 0, 0, local), Action: "user.login",
				Actor: audit.Actor{Kind: audit.KindSystem}, Meta: audit.Meta{RequestID: "r2", UserAgent: "cli"},
			},
			want: audit.Event{
				ID: "own", Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Action: "user.login",
				Outcome: audit.OutcomeSuccess, Actor: audit.Actor{Kind: audit.KindSystem},
				Meta: audit.Meta{RequestID: "r2", IP: ctxMeta.IP, UserAgent: "cli", Via: "http"},
			},
		},
		{
			name: "zero actor on context is ignored",
			ctx:  func(ctx context.Context) context.Context { return audit.WithActor(ctx, audit.Actor{}) },
			in:   audit.Event{Action: "a.b", Outcome: audit.OutcomeDenied},
			want: audit.Event{
				ID: "id-1", Time: fixedNow(), Action: "a.b", Outcome: audit.OutcomeDenied,
				Actor: audit.Actor{Kind: audit.KindAnonymous},
			},
		},
		{
			name: "empty details become nil",
			in:   audit.Event{Action: "a.b", Details: map[string]any{}},
			want: audit.Event{
				ID: "id-1", Time: fixedNow(), Action: "a.b", Outcome: audit.OutcomeSuccess,
				Actor: audit.Actor{Kind: audit.KindAnonymous},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if tt.ctx != nil {
				ctx = tt.ctx(ctx)
			}
			r := audit.New(nil, audit.WithNow(fixedNow), audit.WithNewID(func(time.Time) string { return "id-1" }))
			got, err := r.Prepare(ctx, tt.in)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if g, w := jsonOf(t, got), jsonOf(t, tt.want); g != w {
				t.Errorf("Prepare =\n%s\nwant\n%s", g, w)
			}
		})
	}
}

func TestPrepareInvalid(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   audit.Event
		msg  string
	}{
		{"empty action", audit.Event{}, "action is empty"},
		{"space in action", audit.Event{Action: "user login"}, "contains a space"},
		{"newline in action", audit.Event{Action: "user.login\nfake"}, "contains a space"},
		{"control in action", audit.Event{Action: "user\x00login"}, "contains a space"},
		{"invalid utf-8 in action", audit.Event{Action: "user\xfflogin"}, "contains a space"},
		{"unknown outcome", audit.Event{Action: "a.b", Outcome: "error"}, "unknown outcome"},
		{"time before 1970", audit.Event{Action: "a.b", Time: time.Unix(-1, 0)}, "outside"},
		{"time after ulid range", audit.Event{Action: "a.b", Time: time.UnixMilli(1 << 48)}, "outside"},
		{"details not json", audit.Event{Action: "a.b", Details: map[string]any{"ch": make(chan int)}}, "details"},
		{"details nan", audit.Event{Action: "a.b", Details: map[string]any{"n": math.NaN()}}, "details"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sink := &audit.MemorySink{}
			r := audit.New(sink)
			_, err := r.Prepare(t.Context(), tt.in)
			if !errors.Is(err, audit.ErrInvalidEvent) || !strings.Contains(err.Error(), tt.msg) {
				t.Errorf("Prepare error = %v, want ErrInvalidEvent mentioning %q", err, tt.msg)
			}
			if err := r.Record(t.Context(), tt.in); !errors.Is(err, audit.ErrInvalidEvent) {
				t.Errorf("Record error = %v, want ErrInvalidEvent", err)
			}
			if sink.Len() != 0 {
				t.Errorf("sink got %d events, want none", sink.Len())
			}
		})
	}
}

func TestDetails(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", 100)
	tests := []struct {
		name string
		opts []audit.Option
		in   map[string]any
		want string
	}{
		{"kept", nil, map[string]any{"a": 1}, `{"a":1}`},
		{"default limit keeps small", nil, map[string]any{"big": big}, `{"big":"` + big + `"}`},
		{"over limit", []audit.Option{audit.WithMaxDetailsBytes(50)}, map[string]any{"big": big}, `{"_audit_truncated":110}`},
		{"default limit", nil, map[string]any{"big": strings.Repeat("y", audit.DefaultMaxDetailsBytes)}, `{"_audit_truncated":8202}`},
		{"no limit", []audit.Option{audit.WithMaxDetailsBytes(-1)}, map[string]any{"big": strings.Repeat("y", 3*audit.DefaultMaxDetailsBytes)}, `{"big":"` + strings.Repeat("y", 3*audit.DefaultMaxDetailsBytes) + `"}`},
		{
			"filter masks",
			[]audit.Option{audit.WithDetailsFilter(func(_ context.Context, d map[string]any) map[string]any {
				if _, ok := d["password"]; ok {
					d["password"] = "[REDACTED]"
				}
				return d
			})},
			map[string]any{"password": "hunter2", "user": "alice"},
			`{"password":"[REDACTED]","user":"alice"}`,
		},
		{
			"filter adds to nil",
			[]audit.Option{audit.WithDetailsFilter(func(_ context.Context, d map[string]any) map[string]any {
				d["added"] = true
				return d
			})},
			nil, `{"added":true}`,
		},
		{
			"filter drops",
			[]audit.Option{audit.WithDetailsFilter(func(context.Context, map[string]any) map[string]any { return nil })},
			map[string]any{"a": 1},
			`null`,
		},
		{
			"filter runs before limit",
			[]audit.Option{
				audit.WithMaxDetailsBytes(20),
				audit.WithDetailsFilter(func(context.Context, map[string]any) map[string]any { return map[string]any{"short": 1} }),
			},
			map[string]any{"big": big},
			`{"short":1}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := audit.New(nil, tt.opts...)
			in := audit.Event{Action: "a.b", Details: tt.in}
			got, err := r.Prepare(t.Context(), in)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if g := jsonOf(t, got.Details); g != tt.want {
				t.Errorf("details = %s, want %s", g, tt.want)
			}
		})
	}
}

func TestPrepareDoesNotChangeCallerDetails(t *testing.T) {
	t.Parallel()
	r := audit.New(nil, audit.WithDetailsFilter(func(_ context.Context, d map[string]any) map[string]any {
		d["secret"] = "masked"
		return d
	}))
	in := map[string]any{"secret": "s3cr3t"}
	if _, err := r.Prepare(t.Context(), audit.Event{Action: "a.b", Details: in}); err != nil {
		t.Fatal(err)
	}
	if in["secret"] != "s3cr3t" {
		t.Errorf("caller's details changed to %v", in)
	}
}

func TestDetailsCycle(t *testing.T) {
	t.Parallel()
	selfMap := map[string]any{}
	selfMap["me"] = selfMap
	selfList := []any{nil}
	selfList[0] = selfList
	viaList := map[string]any{}
	viaList["l"] = []any{map[string]any{"back": viaList}}
	shared := map[string]any{"k": "v"}
	for name, d := range map[string]map[string]any{
		"map in map":   selfMap,
		"list in list": {"l": selfList},
		"map via list": viaList,
	} {
		r := audit.New(nil)
		if _, err := r.Prepare(t.Context(), audit.Event{Action: "a.b", Details: d}); !errors.Is(err, audit.ErrInvalidEvent) {
			t.Errorf("%s: error = %v, want ErrInvalidEvent", name, err)
		}
	}
	// The same map twice is not a cycle.
	r := audit.New(nil)
	if _, err := r.Prepare(t.Context(), audit.Event{Action: "a.b", Details: map[string]any{"a": shared, "b": shared}}); err != nil {
		t.Errorf("shared map: %v", err)
	}
}

func TestPrepareDoesNotChangeNestedDetails(t *testing.T) {
	t.Parallel()
	r := audit.New(nil, audit.WithDetailsFilter(func(_ context.Context, d map[string]any) map[string]any {
		user, _ := d["user"].(map[string]any)
		list, _ := d["list"].([]any)
		inner, _ := list[1].(map[string]any)
		user["password"], list[0], inner["k"] = "masked", "masked", "masked"
		return d
	}))
	in := map[string]any{
		"user": map[string]any{"password": "s3cr3t"},
		"list": []any{"a", map[string]any{"k": "v"}},
	}
	got, err := r.Prepare(t.Context(), audit.Event{Action: "a.b", Details: in})
	if err != nil {
		t.Fatal(err)
	}
	if want := (map[string]any{
		"user": map[string]any{"password": "s3cr3t"},
		"list": []any{"a", map[string]any{"k": "v"}},
	}); !reflect.DeepEqual(in, want) {
		t.Errorf("caller's nested details changed to %v", in)
	}
	if user, _ := got.Details["user"].(map[string]any); user["password"] != "masked" {
		t.Errorf("filter result = %v", got.Details)
	}
}

func TestRecord(t *testing.T) {
	t.Parallel()
	t.Run("writes the prepared event", func(t *testing.T) {
		t.Parallel()
		sink := &audit.MemorySink{}
		r := audit.New(sink, audit.WithNow(fixedNow))
		ctx := audit.WithActor(t.Context(), audit.Actor{Kind: audit.KindUser, ID: "u1"})
		if err := r.Record(ctx, audit.Event{Action: "user.login"}); err != nil {
			t.Fatal(err)
		}
		evs := sink.Events()
		if len(evs) != 1 {
			t.Fatalf("got %d events", len(evs))
		}
		id, err := ulid.Parse(evs[0].ID)
		if err != nil || !id.Time().Equal(fixedNow()) {
			t.Errorf("ID %q is not a ULID for the event time (err %v)", evs[0].ID, err)
		}
		if evs[0].Actor.ID != "u1" || !evs[0].Time.Equal(fixedNow()) {
			t.Errorf("event = %+v", evs[0])
		}
	})
	t.Run("canceled context still reaches the sink", func(t *testing.T) {
		t.Parallel()
		type key struct{}
		var gotErr error
		var gotVal any
		r := audit.New(audit.SinkFunc(func(ctx context.Context, _ audit.Event) error {
			gotErr, gotVal = ctx.Err(), ctx.Value(key{})
			return nil
		}))
		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "v"))
		cancel()
		if err := r.Record(ctx, audit.Event{Action: "a.b", Outcome: audit.OutcomeDenied}); err != nil {
			t.Fatal(err)
		}
		if gotErr != nil || gotVal != "v" {
			t.Errorf("sink ctx: err %v, value %v", gotErr, gotVal)
		}
	})
	t.Run("sink error is wrapped", func(t *testing.T) {
		t.Parallel()
		errBoom := errors.New("boom")
		r := audit.New(audit.SinkFunc(func(context.Context, audit.Event) error { return errBoom }))
		err := r.Record(t.Context(), audit.Event{Action: "user.login"})
		if !errors.Is(err, errBoom) || !strings.Contains(err.Error(), "user.login") {
			t.Errorf("Record error = %v", err)
		}
	})
	t.Run("nil sink and zero recorder discard", func(t *testing.T) {
		t.Parallel()
		var zero audit.Recorder
		for _, r := range []*audit.Recorder{audit.New(nil), &zero} {
			if err := r.Record(t.Context(), audit.Event{Action: "a.b"}); err != nil {
				t.Errorf("Record: %v", err)
			}
		}
	})
	t.Run("nil recorder", func(t *testing.T) {
		t.Parallel()
		var r *audit.Recorder
		if err := r.Record(t.Context(), audit.Event{}); err != nil {
			t.Errorf("Record on nil = %v", err)
		}
		r.Emit(t.Context(), audit.Event{})
		got, err := r.Prepare(t.Context(), audit.Event{Action: "a.b"})
		if err != nil || got.ID == "" || got.Time.IsZero() {
			t.Errorf("Prepare on nil = %+v, %v", got, err)
		}
	})
	t.Run("zero recorder ids are ordered", func(t *testing.T) {
		t.Parallel()
		var r audit.Recorder
		prev := ""
		for range 100 {
			e, err := r.Prepare(t.Context(), audit.Event{Action: "a.b", Time: fixedNow()})
			if err != nil {
				t.Fatal(err)
			}
			if e.ID <= prev {
				t.Fatalf("ID %s not after %s", e.ID, prev)
			}
			prev = e.ID
		}
	})
}

func TestEmit(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	failing := audit.SinkFunc(func(context.Context, audit.Event) error { return errors.New("disk full") })
	audit.New(failing, audit.WithLogger(logger)).Emit(t.Context(), audit.Event{Action: "user.login"})
	out := buf.String()
	if !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "action=user.login") || !strings.Contains(out, "disk full") {
		t.Errorf("log = %q", out)
	}
	// Without a logger, failures are dropped silently.
	audit.New(failing).Emit(t.Context(), audit.Event{Action: "user.login"})

	sink := &audit.MemorySink{}
	hook := audit.New(sink).Emit
	hook(t.Context(), audit.Event{Action: "user.logout"})
	if sink.Len() != 1 {
		t.Errorf("Emit wrote %d events, want 1", sink.Len())
	}
}

func TestRecorderConcurrent(t *testing.T) {
	t.Parallel()
	sink := &audit.MemorySink{}
	r := audit.New(sink)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				r.Emit(t.Context(), audit.Event{Action: "item.touch", Details: map[string]any{"n": 1}})
			}
		})
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, e := range sink.Events() {
		if seen[e.ID] {
			t.Fatalf("duplicate ID %s", e.ID)
		}
		seen[e.ID] = true
	}
	if len(seen) != 400 {
		t.Errorf("got %d events, want 400", len(seen))
	}
}

func TestTruncationMarkerIsUnambiguous(t *testing.T) {
	t.Parallel()
	rec := audit.New(nil)
	_, err := rec.Prepare(t.Context(), audit.Event{Action: "a.b", Details: map[string]any{audit.TruncatedKey: 1}})
	if !errors.Is(err, audit.ErrInvalidEvent) {
		t.Fatalf("details with reserved key: err = %v, want ErrInvalidEvent", err)
	}
	filtered := audit.New(nil, audit.WithDetailsFilter(func(context.Context, map[string]any) map[string]any {
		return map[string]any{audit.TruncatedKey: 1}
	}))
	if _, err := filtered.Prepare(t.Context(), audit.Event{Action: "a.b"}); !errors.Is(err, audit.ErrInvalidEvent) {
		t.Fatalf("filter output with reserved key: err = %v, want ErrInvalidEvent", err)
	}
	big := audit.New(nil, audit.WithMaxDetailsBytes(10))
	ev, err := big.Prepare(t.Context(), audit.Event{Action: "a.b", Details: map[string]any{"truncated": true, "bytes": 99, "pad": strings.Repeat("x", 50)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ev.Details[audit.TruncatedKey]; !ok || len(ev.Details) != 1 {
		t.Fatalf("details = %v, want only the marker", ev.Details)
	}
}

func TestFieldsAreCapped(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 2000) // 4000 bytes
	ctx := audit.WithMeta(audit.WithActor(t.Context(), audit.Actor{Kind: "user", ID: "u", Name: long}), audit.Meta{UserAgent: long, RequestID: long})
	ev, err := audit.New(nil).Prepare(ctx, audit.Event{Action: "a.b", Reason: long, Target: audit.Target{ID: long, Name: long, Kind: long}})
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{
		"reason": ev.Reason, "actor.name": ev.Actor.Name, "target.id": ev.Target.ID, "target.name": ev.Target.Name,
		"target.kind": ev.Target.Kind, "meta.user_agent": ev.Meta.UserAgent, "meta.request_id": ev.Meta.RequestID,
	} {
		if len(s) != audit.DefaultMaxFieldBytes || !utf8.ValidString(s) {
			t.Errorf("%s: len = %d valid = %v, want %d and valid UTF-8", name, len(s), utf8.ValidString(s), audit.DefaultMaxFieldBytes)
		}
	}
	short, err := audit.New(nil, audit.WithMaxFieldBytes(5)).Prepare(t.Context(), audit.Event{Action: "a.b", Reason: "héllo wörld"})
	if err != nil || short.Reason != "hé"+"ll" {
		t.Errorf("custom limit: reason = %q err = %v", short.Reason, err)
	}
	unlimited, _ := audit.New(nil, audit.WithMaxFieldBytes(-1)).Prepare(t.Context(), audit.Event{Action: "a.b", Reason: long})
	if unlimited.Reason != long {
		t.Error("negative limit should not cap")
	}
	if _, err := audit.New(nil).Prepare(t.Context(), audit.Event{Action: strings.Repeat("a", 2000)}); !errors.Is(err, audit.ErrInvalidEvent) {
		t.Errorf("long action: err = %v, want ErrInvalidEvent", err)
	}
}
