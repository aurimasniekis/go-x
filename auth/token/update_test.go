package token_test

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
)

// noUpdateStore hides the Updater methods of a store.
type noUpdateStore struct{ token.Store[testScope] }

func TestRename(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	raw, rec := e.issue(t, token.IssueInput[testScope]{Name: "old", OwnerID: "alice"})
	if err := e.m.Rename(ctx, rec.ID, "new"); err != nil {
		t.Fatal(err)
	}
	if ev := e.audit.last(t); ev.Type != token.EventRenamed || ev.TokenID != rec.ID || ev.OwnerID != "alice" || ev.Name != "new" {
		t.Errorf("audit = %+v", ev)
	}
	if ev := e.audit.last(t); ev.Type.String() != "renamed" {
		t.Errorf("event type = %q", ev.Type)
	}
	got, err := e.m.Get(ctx, rec.ID)
	if err != nil || got.Name != "new" || !got.ExpiresAt.Equal(rec.ExpiresAt) || got.Hint != rec.Hint {
		t.Errorf("record = %+v, %v", got, err)
	}
	if _, err := e.m.Authenticate(ctx, raw, netip.Addr{}); err != nil {
		t.Errorf("Authenticate after Rename = %v", err)
	}
	if err := e.m.Rename(ctx, rec.ID, ""); err != nil {
		t.Errorf("Rename to empty = %v", err)
	}
}

func TestRenameErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	_, rec := e.issue(t, token.IssueInput[testScope]{Name: "old"})
	if err := e.m.Rename(ctx, rec.ID, string(make([]byte, token.MaxNameLen+1))); !errors.Is(err, token.ErrInvalidName) {
		t.Errorf("Rename(too long) = %v", err)
	}
	if err := e.m.Rename(ctx, rec.ID, "\xff"); !errors.Is(err, token.ErrInvalidName) {
		t.Errorf("Rename(not UTF-8) = %v", err)
	}
	if err := e.m.Rename(ctx, "missing", "x"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("Rename(missing) = %v", err)
	}
	if err := e.m.Revoke(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	n := len(e.audit.events)
	if err := e.m.Rename(ctx, rec.ID, "x"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("Rename(revoked) = %v", err)
	}
	if got, _ := e.m.Get(ctx, rec.ID); got.Name != "old" {
		t.Errorf("revoked token renamed to %q", got.Name)
	}
	if len(e.audit.events) != n {
		t.Error("a refused Rename emitted an event")
	}
}

func TestSetExpiry(t *testing.T) {
	t.Parallel()
	e := newEnv(t, token.WithNeverExpires(true))
	ctx := t.Context()
	raw, rec := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice", TTL: time.Hour})
	now := e.clock.Now()

	for _, want := range []time.Time{now.Add(24 * time.Hour), now.Add(2 * time.Hour), {}, now.Add(token.DefaultMinTTL), now.Add(token.DefaultMaxTTL)} {
		if err := e.m.SetExpiry(ctx, rec.ID, want); err != nil {
			t.Fatalf("SetExpiry(%v) = %v", want, err)
		}
		got, err := e.m.Get(ctx, rec.ID)
		if err != nil || !got.ExpiresAt.Equal(want) {
			t.Errorf("ExpiresAt = %v, %v; want %v", got.ExpiresAt, err, want)
		}
		if ev := e.audit.last(t); ev.Type != token.EventExpiryChanged || ev.TokenID != rec.ID || ev.OwnerID != "alice" || !ev.ExpiresAt.Equal(want) {
			t.Errorf("audit = %+v", ev)
		}
	}
	if e.audit.last(t).Type.String() != "expiry_changed" {
		t.Error("event type name")
	}

	// The new expiry takes effect: shorten, then pass it.
	if err := e.m.SetExpiry(ctx, rec.ID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(2 * time.Hour)
	if _, err := e.m.Authenticate(ctx, raw, netip.Addr{}); !errors.Is(err, token.ErrInvalid) {
		t.Errorf("Authenticate after the shortened expiry = %v", err)
	}
	// An expired token can be revived.
	if err := e.m.SetExpiry(ctx, rec.ID, e.clock.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Authenticate(ctx, raw, netip.Addr{}); err != nil {
		t.Errorf("Authenticate after reviving = %v", err)
	}
}

func TestSetExpiryBounds(t *testing.T) {
	t.Parallel()
	e := newEnv(t, token.WithTTLBounds(time.Hour, 48*time.Hour), token.WithDefaultTTL(2*time.Hour))
	ctx := t.Context()
	_, rec := e.issue(t, token.IssueInput[testScope]{TTL: 2 * time.Hour})
	now := e.clock.Now()
	tests := []struct {
		name string
		at   time.Time
		want error
	}{
		{"below minimum", now.Add(time.Hour - time.Second), token.ErrInvalidTTL},
		{"in the past", now.Add(-time.Hour), token.ErrInvalidTTL},
		{"above maximum", now.Add(48*time.Hour + time.Second), token.ErrInvalidTTL},
		{"never not allowed", time.Time{}, token.ErrInvalidTTL},
		{"minimum", now.Add(time.Hour), nil},
		{"maximum", now.Add(48 * time.Hour), nil},
	}
	for _, tc := range tests {
		if err := e.m.SetExpiry(ctx, rec.ID, tc.at); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("%s: SetExpiry = %v, want %v", tc.name, err, tc.want)
		}
	}
	// Refused calls changed nothing.
	got, _ := e.m.Get(ctx, rec.ID)
	if !got.ExpiresAt.Equal(now.Add(48 * time.Hour)) {
		t.Errorf("ExpiresAt = %v", got.ExpiresAt)
	}
}

func TestSetExpiryParentAndChildren(t *testing.T) {
	t.Parallel()
	e := newEnv(t, token.WithNeverExpires(true))
	ctx := t.Context()
	now := e.clock.Now()
	_, parent := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice", TTL: 10 * time.Hour})
	_, child := e.issue(t, token.IssueInput[testScope]{ParentID: parent.ID, TTL: 5 * time.Hour})
	_, forever := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice", NeverExpires: true})
	_, foreverKid := e.issue(t, token.IssueInput[testScope]{ParentID: forever.ID, NeverExpires: true})

	// A child cannot outlive its parent.
	if err := e.m.SetExpiry(ctx, child.ID, now.Add(11*time.Hour)); !errors.Is(err, token.ErrInvalidParent) {
		t.Errorf("child past parent = %v", err)
	}
	if err := e.m.SetExpiry(ctx, child.ID, time.Time{}); !errors.Is(err, token.ErrInvalidParent) {
		t.Errorf("child never expires under a parent that does = %v", err)
	}
	if err := e.m.SetExpiry(ctx, child.ID, now.Add(10*time.Hour)); err != nil {
		t.Errorf("child up to the parent's expiry = %v", err)
	}
	// A parent cannot be cut below an active child.
	if err := e.m.SetExpiry(ctx, parent.ID, now.Add(9*time.Hour)); !errors.Is(err, token.ErrInvalidTTL) {
		t.Errorf("parent below child = %v", err)
	}
	if err := e.m.SetExpiry(ctx, child.ID, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := e.m.SetExpiry(ctx, parent.ID, now.Add(3*time.Hour)); err != nil {
		t.Errorf("parent after shortening the child = %v", err)
	}
	// A parent can be extended; then the child can follow.
	if err := e.m.SetExpiry(ctx, parent.ID, now.Add(20*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := e.m.SetExpiry(ctx, child.ID, now.Add(20*time.Hour)); err != nil {
		t.Errorf("child after extending the parent = %v", err)
	}
	// A parent without expiry allows any child expiry, and its child without
	// expiry blocks shortening it.
	if err := e.m.SetExpiry(ctx, forever.ID, now.Add(time.Hour*72)); !errors.Is(err, token.ErrInvalidTTL) {
		t.Errorf("parent below a child that never expires = %v", err)
	}
	if err := e.m.SetExpiry(ctx, foreverKid.ID, now.Add(time.Hour)); err != nil {
		t.Errorf("child of a parent that never expires = %v", err)
	}
	if err := e.m.SetExpiry(ctx, forever.ID, now.Add(time.Hour*72)); err != nil {
		t.Errorf("parent after shortening its child = %v", err)
	}
	// Revoked children do not block.
	if err := e.m.Revoke(ctx, child.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.m.SetExpiry(ctx, parent.ID, now.Add(time.Hour)); err != nil {
		t.Errorf("parent with only a revoked child = %v", err)
	}
}

func TestSetExpiryErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	_, rec := e.issue(t, token.IssueInput[testScope]{TTL: time.Hour})
	at := e.clock.Now().Add(2 * time.Hour)
	if err := e.m.SetExpiry(ctx, "missing", at); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("SetExpiry(missing) = %v", err)
	}
	if err := e.m.Revoke(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	n := len(e.audit.events)
	if err := e.m.SetExpiry(ctx, rec.ID, at); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("SetExpiry(revoked) = %v", err)
	}
	if len(e.audit.events) != n {
		t.Error("a refused SetExpiry emitted an event")
	}
}

func TestUpdateUnsupported(t *testing.T) {
	t.Parallel()
	store := noUpdateStore{token.NewMemoryStore[testScope]()}
	m, err := token.NewManager(testFormat, token.Store[testScope](store))
	if err != nil {
		t.Fatal(err)
	}
	_, rec, err := m.Issue(t.Context(), token.IssueInput[testScope]{})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Rename(t.Context(), rec.ID, "x"); !errors.Is(err, token.ErrUpdateUnsupported) {
		t.Errorf("Rename = %v", err)
	}
	if err := m.SetExpiry(t.Context(), rec.ID, time.Now().Add(time.Hour)); !errors.Is(err, token.ErrUpdateUnsupported) {
		t.Errorf("SetExpiry = %v", err)
	}
	if err := m.RenameTx(t.Context(), nil, rec.ID, "x"); !errors.Is(err, token.ErrTxUnsupported) {
		t.Errorf("RenameTx = %v", err)
	}
}

// txNoUpdate has the TxStore methods of the memory store but no updates.
type txNoUpdate struct{ token.TxStore[testScope] }

func TestUpdateTxUnsupported(t *testing.T) {
	t.Parallel()
	m, err := token.NewManager(testFormat, token.Store[testScope](txNoUpdate{token.NewMemoryStore[testScope]()}))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RenameTx(t.Context(), nil, "x", "n"); !errors.Is(err, token.ErrUpdateUnsupported) {
		t.Errorf("RenameTx = %v", err)
	}
	if err := m.SetExpiryTx(t.Context(), nil, "x", time.Now().Add(time.Hour)); !errors.Is(err, token.ErrUpdateUnsupported) {
		t.Errorf("SetExpiryTx = %v", err)
	}
}

func TestUpdateTx(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	_, rec := e.issue(t, token.IssueInput[testScope]{Name: "old", OwnerID: "alice", TTL: time.Hour})
	if err := e.m.RenameTx(ctx, nil, rec.ID, "new"); err != nil {
		t.Fatal(err)
	}
	if ev := e.audit.last(t); ev.Type != token.EventRenamed {
		t.Errorf("audit = %+v", ev)
	}
	at := e.clock.Now().Add(3 * time.Hour)
	if err := e.m.SetExpiryTx(ctx, nil, rec.ID, at); err != nil {
		t.Fatal(err)
	}
	if ev := e.audit.last(t); ev.Type != token.EventExpiryChanged {
		t.Errorf("audit = %+v", ev)
	}
	got, _ := e.m.Get(ctx, rec.ID)
	if got.Name != "new" || !got.ExpiresAt.Equal(at) {
		t.Errorf("record = %+v", got)
	}
}
