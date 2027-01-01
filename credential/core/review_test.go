package credential_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	credential "github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/credential/core/credentialtest"
	"github.com/aurimasniekis/go-x/redact"
)

type ctxKey struct{}

// The provider call is shared, so nothing of the first caller may reach it.
func TestProviderContextCarriesNoCallerValues(t *testing.T) {
	t.Parallel()
	var value any
	var trace *httptrace.ClientTrace
	var deadline bool
	b := newBroker(t, []credential.Binding{binding(credential.Func(
		func(ctx context.Context, _ string) (credential.Material, error) {
			value, trace = ctx.Value(ctxKey{}), httptrace.ContextClientTrace(ctx)
			_, deadline = ctx.Deadline()
			return credential.Material{Secret: redact.NewSecret(secret)}, nil
		}))})
	ctx := context.WithValue(t.Context(), ctxKey{}, "alice")
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{})
	if _, _, err := attach(ctx, t, b); err != nil {
		t.Fatal(err)
	}
	if value != nil || trace != nil || !deadline {
		t.Errorf("value %v, trace %t, deadline %t", value, trace != nil, deadline)
	}
}

func TestMethodAndTenantAreBounded(t *testing.T) {
	t.Parallel()
	var events audit.MemorySink
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))},
		credential.WithAudit(audit.New(&events)))
	for _, method := range []string{strings.Repeat("A", 9000), strings.Repeat("A", 33), "GE T", "GET\r\n"} {
		events.Reset()
		req := newRequest(t, "https://api.example.com/")
		req.Method = method
		if _, err := b.Attach(t.Context(), "acme", "api", req); !errors.Is(err, credential.ErrInvalidRequest) {
			t.Fatalf("method of %d bytes: %v", len(method), err)
		}
		e := events.Events()[0]
		if e.Details["host"] != "api.example.com" || e.Details["tenant"] != "acme" || e.Details["method"] != nil {
			t.Errorf("details = %.100v", e.Details)
		}
	}
	for _, method := range []string{"", "BASELINE-CONTROL", strings.Repeat("A", 32)} {
		req := newRequest(t, "https://api.example.com/")
		req.Method = method
		if _, err := b.Attach(t.Context(), "acme", "api", req); err != nil {
			t.Errorf("method %q: %v", method, err)
		}
	}
	events.Reset()
	// The first byte puts a two-byte character across the limit.
	long := "x" + strings.Repeat("\xc3\xa9", 5000)
	_, err := b.Attach(t.Context(), long, "api", newRequest(t, "https://api.example.com/"))
	if !errors.Is(err, credential.ErrUnknownRef) {
		t.Fatal(err)
	}
	e := events.Events()[0]
	if got, ok := e.Details["tenant"].(string); !ok || got != long[:255] || e.Details["host"] != "api.example.com" {
		t.Errorf("details = %.100v", e.Details)
	}
	for _, change := range []func(*credential.Binding){
		func(bd *credential.Binding) { bd.Tenant = strings.Repeat("t", 257) },
		func(bd *credential.Binding) { bd.Ref = strings.Repeat("r", 257) },
	} {
		bd := binding(credential.Static(secret))
		change(&bd)
		if _, err := credential.New([]credential.Binding{bd}); !errors.Is(err, credential.ErrInvalidBinding) {
			t.Errorf("long name: %v", err)
		}
	}
}

// A provider's or scheme's error that wraps one of the broker's sentinels must
// not change how the broker records the refusal.
func TestAuditReasonIgnoresCauses(t *testing.T) {
	t.Parallel()
	sentinels := []error{
		credential.ErrUnknownRef, credential.ErrInsecure, credential.ErrHostNotBound,
		credential.ErrInvalidRequest, credential.ErrUnavailable, credential.ErrScheme, credential.ErrAudit,
		credential.ErrRedirect,
	}
	for _, sentinel := range sentinels {
		cause := fmt.Errorf("theirs: %w", sentinel)
		failingProvider := binding(credential.Func(func(context.Context, string) (credential.Material, error) {
			return credential.Material{}, cause
		}))
		failingScheme := binding(credential.Static(secret))
		failingScheme.Scheme = func(*http.Request, credential.Material) error { return cause }
		for reason, bd := range map[string]credential.Binding{"unavailable": failingProvider, "scheme_failed": failingScheme} {
			var events audit.MemorySink
			b := newBroker(t, []credential.Binding{bd}, credential.WithAudit(audit.New(&events)))
			if _, _, err := attach(t.Context(), t, b); !errors.Is(err, sentinel) {
				t.Fatalf("%v: %v", sentinel, err)
			}
			got := events.Events()
			if len(got) != 1 || got[0].Reason != reason || got[0].Outcome != audit.OutcomeFailure {
				t.Errorf("%v: events = %+v, want %s", sentinel, got, reason)
			}
		}
		down := audit.New(audit.SinkFunc(func(context.Context, audit.Event) error { return errors.New("down") }))
		b := newBroker(t, []credential.Binding{failingProvider}, credential.WithAudit(down))
		_, _, err := attach(t.Context(), t, b)
		if err == nil || b.AuditLost() != 1 {
			t.Errorf("%v: lost = %d, want 1", sentinel, b.AuditLost())
		}
	}
}

func TestAuditReasons(t *testing.T) {
	t.Parallel()
	var events audit.MemorySink
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	slow := binding(credential.Func(func(context.Context, string) (credential.Material, error) {
		close(started)
		<-release
		return credential.Material{Secret: redact.NewSecret(secret)}, nil
	}))
	slow.Ref = "slow"
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret)), slow},
		credential.WithAudit(audit.New(&events)))
	check := func(reason string, outcome audit.Outcome) {
		t.Helper()
		got := events.Events()
		if len(got) != 1 || got[0].Reason != reason || got[0].Outcome != outcome {
			t.Errorf("events = %+v, want %s", got, reason)
		}
		events.Reset()
	}
	for _, tt := range []struct{ reason, ref, url string }{
		{"unknown_ref", "nope", "https://api.example.com/"},
		{"insecure", "api", "http://api.example.com/"},
		{"host_not_bound", "api", "https://evil.example.net/"},
		{"invalid_request", "api", "https://api.example.com./"},
	} {
		if _, err := b.Attach(t.Context(), "acme", tt.ref, newRequest(t, tt.url)); err == nil {
			t.Fatal(tt.reason)
		}
		check(tt.reason, audit.OutcomeDenied)
	}

	// Canceled while waiting for the provider.
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
	}()
	req := newRequest(t, "https://api.example.com/")
	if _, err := b.Attach(ctx, "acme", "slow", req); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	check("unavailable", audit.OutcomeFailure)
}

// A query scheme must not write the secret into a URL that another request
// shares with the one being sent.
func TestAttachCopiesTheURL(t *testing.T) {
	t.Parallel()
	bd := binding(credential.Static(secret))
	bd.Scheme = func(r *http.Request, m credential.Material) error {
		r.URL.RawQuery = "key=" + m.Secret.Reveal()
		return nil
	}
	b := newBroker(t, []credential.Binding{bd})
	original := newRequest(t, "https://api.example.com/")
	shallow := original.WithContext(t.Context())
	if _, err := b.Attach(t.Context(), "acme", "api", shallow); err != nil {
		t.Fatal(err)
	}
	if original.URL.RawQuery != "" || shallow.URL.RawQuery != "key="+secret {
		t.Errorf("original %q, sent %q", original.URL.RawQuery, shallow.URL.RawQuery)
	}
}

func TestPanicLeavesNoSecret(t *testing.T) {
	t.Parallel()
	query := func(r *http.Request, m credential.Material) {
		r.Header.Set("X-Key", m.Secret.Reveal())
		r.URL.RawQuery = "key=" + m.Secret.Reveal()
	}
	for name, setup := range map[string]func(*credential.Binding) credential.Option{
		"scheme": func(bd *credential.Binding) credential.Option {
			bd.Scheme = func(r *http.Request, m credential.Material) error {
				query(r, m)
				panic("boom")
			}
			return nil
		},
		"audit sink": func(*credential.Binding) credential.Option {
			return credential.WithAudit(audit.New(audit.SinkFunc(func(context.Context, audit.Event) error {
				panic("boom")
			})))
		},
		"observer": func(*credential.Binding) credential.Option {
			return credential.WithObserver(func(context.Context, credential.Observation) { panic("boom") })
		},
	} {
		bd := binding(credential.Static(secret))
		opt := setup(&bd)
		b := newBroker(t, []credential.Binding{bd}, opt)
		req := newRequest(t, "https://api.example.com/p")
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			_, _ = b.Attach(t.Context(), "acme", "api", req)
		}()
		if len(req.Header) != 0 || req.URL.String() != "https://api.example.com/p" {
			t.Errorf("%s: the request keeps %v %v", name, req.Header, req.URL)
		}
	}
}

func TestReplaceIsAudited(t *testing.T) {
	t.Parallel()
	var events audit.MemorySink
	var fail bool
	sink := audit.SinkFunc(func(ctx context.Context, e audit.Event) error {
		if fail {
			return errors.New("disk full")
		}
		return events.Write(ctx, e)
	})
	b := newBroker(t, []credential.Binding{binding(credential.Static("old"))}, credential.WithAudit(audit.New(sink)))
	if events.Len() != 0 {
		t.Fatal("New records the first set")
	}
	ctx := audit.WithActor(t.Context(), audit.Actor{Kind: audit.KindUser, ID: "admin"})
	if err := b.Replace(ctx, []credential.Binding{binding(credential.Static(secret))}); err != nil {
		t.Fatal(err)
	}
	e := events.Events()[0]
	data, err := json.Marshal(e.Details)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"bindings":[{"hosts":["api.example.com","*.files.example.com","192.0.2.7","2001:db8::1"],` +
		`"ref":"api","tenant":"acme"}],"count":1,"omitted":0}`
	if e.Action != "credential.bindings.replace" || e.Actor.ID != "admin" || string(data) != want {
		t.Errorf("event = %s %v %s", e.Action, e.Actor, data)
	}

	fail = true
	err = b.Replace(ctx, nil)
	if !errors.Is(err, credential.ErrAudit) || b.AuditLost() != 1 {
		t.Fatalf("error = %v, lost %d", err, b.AuditLost())
	}
	fail = false
	if got, _, err := attach(t.Context(), t, b); err != nil || got != "Bearer "+secret {
		t.Errorf("the old set is gone: %v", err)
	}
}

func TestReplaceBestEffortAudit(t *testing.T) {
	t.Parallel()
	down := audit.New(audit.SinkFunc(func(context.Context, audit.Event) error { return errors.New("down") }))
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))},
		credential.WithAudit(down), credential.WithBestEffortAudit())
	if err := b.Replace(t.Context(), nil); err != nil || b.AuditLost() != 1 {
		t.Fatalf("error = %v, lost %d", err, b.AuditLost())
	}
	if _, _, err := attach(t.Context(), t, b); !errors.Is(err, credential.ErrUnknownRef) {
		t.Errorf("not replaced: %v", err)
	}
}

func TestReplaceEventFitsTheLimit(t *testing.T) {
	t.Parallel()
	var events audit.MemorySink
	b := newBroker(t, nil, credential.WithAudit(audit.New(&events)))
	bindings := make([]credential.Binding, 500)
	for i := range bindings {
		bindings[i] = binding(credential.Static(secret))
		bindings[i].Ref = fmt.Sprintf("ref-%d", i)
	}
	if err := b.Replace(t.Context(), bindings); err != nil {
		t.Fatal(err)
	}
	d := events.Events()[0].Details
	listed, ok := d["bindings"].([]any)
	omitted, ok2 := d["omitted"].(int)
	if !ok || !ok2 || len(listed) == 0 || omitted == 0 || len(listed)+omitted != 500 || d["count"] != 500 {
		t.Errorf("listed %d, omitted %v, details %.200v", len(listed), d["omitted"], d)
	}
}

// echo answers 200 for "Bearer "+want and 401 otherwise, after running before.
func echo(sent *[]string, want string, before func()) roundTripper {
	return func(r *http.Request) (*http.Response, error) {
		*sent = append(*sent, r.Header.Get("Authorization"))
		if before != nil {
			before()
		}
		status := http.StatusUnauthorized
		if r.Header.Get("Authorization") == "Bearer "+want {
			status = http.StatusOK
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
}

func TestTransportRetriesAfterReplace(t *testing.T) {
	t.Parallel()
	kept := credentialtest.New("v1", "v2")
	for name, tt := range map[string]struct{ first, second credential.Provider }{
		// Both have version "1".
		"another static secret": {credential.Static("v1"), credential.Static("v2")},
		// The new binding does not know of the refusal.
		"the same provider": {kept, kept},
	} {
		b := newBroker(t, []credential.Binding{binding(tt.first)})
		var sent []string
		replaced := false
		base := echo(&sent, "v2", func() {
			if !replaced {
				replaced = true
				if err := b.Replace(t.Context(), []credential.Binding{binding(tt.second)}); err != nil {
					t.Error(err)
				}
			}
		})
		res, err := b.Transport("acme", "api", base).RoundTrip(newRequest(t, "https://api.example.com/"))
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || !slices.Equal(sent, []string{"Bearer v1", "Bearer v2"}) {
			t.Errorf("%s: status %d, sent %q", name, res.StatusCode, sent)
		}
	}
}

func TestRedirectRefusalIsRecorded(t *testing.T) {
	t.Parallel()
	var events audit.MemorySink
	var seen []credential.Observation
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))},
		credential.WithAudit(audit.New(&events)),
		credential.WithObserver(func(_ context.Context, o credential.Observation) { seen = append(seen, o) }))
	req := newRequest(t, "https://api.example.com/next")
	req.Response = &http.Response{StatusCode: http.StatusFound, Body: http.NoBody}
	res, err := b.Transport("acme", "api", nil).RoundTrip(req)
	if err == nil {
		_ = res.Body.Close()
	}
	if !errors.Is(err, credential.ErrRedirect) {
		t.Fatal(err)
	}
	got := events.Events()
	if len(got) != 1 || got[0].Reason != "redirect" || got[0].Outcome != audit.OutcomeDenied ||
		got[0].Details["host"] != "api.example.com" {
		t.Errorf("events = %+v", got)
	}
	if len(seen) != 1 || !errors.Is(seen[0].Err, credential.ErrRedirect) {
		t.Errorf("observations = %+v", seen)
	}
}

func TestReplaceStartsRefreshStateAnew(t *testing.T) {
	t.Parallel()
	var stale []string
	p := credential.Func(func(_ context.Context, s string) (credential.Material, error) {
		stale = append(stale, s)
		return credential.Material{Secret: redact.NewSecret(secret), Version: "1"}, nil
	})
	b := newBroker(t, []credential.Binding{binding(p)})
	_, done, err := attach(t.Context(), t, b)
	if err != nil {
		t.Fatal(err)
	}
	done(http.StatusUnauthorized)
	if _, _, err := attach(t.Context(), t, b); err != nil {
		t.Fatal(err)
	}
	if err := b.Replace(t.Context(), []credential.Binding{binding(p)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := attach(t.Context(), t, b); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stale, []string{"", "1", ""}) {
		t.Errorf("stale = %q", stale)
	}
}

func TestTransportAsksAFailingProviderOnce(t *testing.T) {
	t.Parallel()
	calls := 0
	failing := credential.Func(func(context.Context, string) (credential.Material, error) {
		calls++
		return credential.Material{}, errors.New("down")
	})
	b := newBroker(t, []credential.Binding{binding(credential.Static("v1"))})
	var sent []string
	base := echo(&sent, "v2", func() {
		if err := b.Replace(t.Context(), []credential.Binding{binding(failing)}); err != nil {
			t.Error(err)
		}
	})
	res, err := b.Transport("acme", "api", base).RoundTrip(newRequest(t, "https://api.example.com/"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized || len(sent) != 1 || calls != 1 {
		t.Errorf("status %d, sends %d, provider calls %d", res.StatusCode, len(sent), calls)
	}
}

func TestTransportRetriesACorrectedUsername(t *testing.T) {
	t.Parallel()
	basic := func(user string) []credential.Binding {
		bd := binding(credential.Static(secret, credential.WithUsername(user)))
		bd.Scheme = credential.Basic
		return []credential.Binding{bd}
	}
	b := newBroker(t, basic("wrong"))
	var users []string
	base := roundTripper(func(r *http.Request) (*http.Response, error) {
		user, _, _ := r.BasicAuth()
		users = append(users, user)
		status := http.StatusOK
		if user != "right" {
			status = http.StatusUnauthorized
			if err := b.Replace(t.Context(), basic("right")); err != nil {
				t.Error(err)
			}
		}
		return &http.Response{StatusCode: status, Body: http.NoBody}, nil
	})
	res, err := b.Transport("acme", "api", base).RoundTrip(newRequest(t, "https://api.example.com/"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || !slices.Equal(users, []string{"wrong", "right"}) {
		t.Errorf("status %d, users %q", res.StatusCode, users)
	}
}
