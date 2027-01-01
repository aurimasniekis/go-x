package credential_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	credential "github.com/aurimasniekis/go-x/credential/core"
)

func TestAuditEvents(t *testing.T) {
	t.Parallel()
	var events audit.MemorySink
	var seen []credential.Observation
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))},
		credential.WithAudit(audit.New(&events)),
		credential.WithObserver(func(_ context.Context, o credential.Observation) { seen = append(seen, o) }))
	ctx, cancel := context.WithCancel(t.Context())
	req := newRequest(t, "https://api.example.com/private?x=1")
	done, err := b.Attach(ctx, "acme", "api", req)
	if err != nil {
		t.Fatal(err)
	}
	cancel() // done still records
	done(http.StatusUnauthorized)
	done(http.StatusOK)
	_, err = b.Attach(t.Context(), "acme", "api", newRequest(t, "https://evil.example.net/"))
	if !errors.Is(err, credential.ErrHostNotBound) {
		t.Fatal(err)
	}

	type row struct {
		outcome audit.Outcome
		reason  string
		host    any
	}
	var got []row
	for _, e := range events.Events() {
		if e.Action != "credential.use" || e.Target.ID != "api" || e.Details["tenant"] != "acme" ||
			e.Details["method"] != http.MethodGet || len(e.Details) != 3 {
			t.Errorf("event = %+v", e)
		}
		got = append(got, row{e.Outcome, e.Reason, e.Details["host"]})
	}
	want := []row{
		{audit.OutcomeSuccess, "", "api.example.com"},
		{audit.OutcomeFailure, "upstream_refused", "api.example.com"},
		{audit.OutcomeDenied, "host_not_bound", "evil.example.net"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v", got)
	}
	if len(seen) != 3 || seen[0].Done || seen[0].Err != nil || !seen[1].Done ||
		seen[1].Status != http.StatusUnauthorized || !errors.Is(seen[2].Err, credential.ErrHostNotBound) {
		t.Errorf("observations = %+v", seen)
	}
}

func TestAuditFailureRefuses(t *testing.T) {
	t.Parallel()
	down := errors.New("disk full")
	rec := audit.New(audit.SinkFunc(func(context.Context, audit.Event) error { return down }))
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))}, credential.WithAudit(rec))
	req := newRequest(t, "https://api.example.com/")
	req.Header.Set("Authorization", "mine")
	done, err := b.Attach(t.Context(), "acme", "api", req)
	if !errors.Is(err, credential.ErrAudit) || !errors.Is(err, down) || done != nil {
		t.Fatalf("error = %v", err)
	}
	if n := b.AuditLost(); n != 1 {
		t.Errorf("AuditLost = %d, want 1", n)
	}
	if got := req.Header.Get("Authorization"); got != "mine" {
		t.Errorf("Authorization = %q", got)
	}
}

func TestBestEffortAudit(t *testing.T) {
	t.Parallel()
	rec := audit.New(audit.SinkFunc(func(context.Context, audit.Event) error { return errors.New("disk full") }))
	var seen []credential.Observation
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))},
		credential.WithAudit(rec), credential.WithBestEffortAudit(),
		credential.WithObserver(func(_ context.Context, o credential.Observation) { seen = append(seen, o) }))
	got, done, err := attach(t.Context(), t, b)
	if err != nil || got != "Bearer "+secret {
		t.Fatalf("attach: %v", err)
	}
	done(http.StatusUnauthorized)
	_, err = b.Attach(t.Context(), "acme", "nope", newRequest(t, "https://api.example.com/"))
	if !errors.Is(err, credential.ErrUnknownRef) {
		t.Fatal(err)
	}
	if n := b.AuditLost(); n != 3 {
		t.Errorf("AuditLost = %d, want 3", n)
	}
	for _, o := range seen {
		if !o.AuditLost {
			t.Errorf("observation does not report the loss: %+v", o)
		}
	}
}
