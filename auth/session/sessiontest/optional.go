package sessiontest

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

// reauthenticate checks [session.ReauthStore.Reauthenticate].
func reauthenticate(t *testing.T, st session.Store) {
	t.Helper()
	rs, ok := st.(session.ReauthStore)
	if !ok {
		t.Skip("store does not implement session.ReauthStore")
	}
	ctx := t.Context()
	want := create(t, st, 1, "alice") // limited
	other := create(t, st, 2, "alice")
	check := func(step string) {
		t.Helper()
		got, sec, err := st.ByDigest(ctx, digest(1))
		if err != nil {
			t.Fatalf("ByDigest: %v", err)
		}
		if d := diff(got, want); d != "" {
			t.Errorf("after %s: %s", step, d)
		}
		if !bytes.Equal(sec, secret(1)) {
			t.Errorf("after %s: CSRF secret changed", step)
		}
	}
	var none time.Time

	want.AuthAt = base().Add(time.Minute)
	if err := rs.Reauthenticate(ctx, digest(1), want.AuthAt, none); err != nil {
		t.Fatalf("Reauthenticate(authAt): %v", err)
	}
	check("Reauthenticate(authAt)")
	want.MFAAt = base().Add(2 * time.Minute)
	if err := rs.Reauthenticate(ctx, digest(1), none, want.MFAAt); err != nil {
		t.Fatalf("Reauthenticate(mfaAt): %v", err)
	}
	check("Reauthenticate(mfaAt)")
	if err := rs.Reauthenticate(ctx, digest(1), base(), base()); err != nil {
		t.Fatalf("Reauthenticate(earlier): %v", err)
	}
	check("Reauthenticate(earlier times)")
	if d := diff(get(t, st, 2), other); d != "" {
		t.Errorf("another session changed: %s", d)
	}

	later := base().Add(time.Hour)
	if err := rs.Reauthenticate(ctx, digest(9), later, later); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("Reauthenticate(unknown) = %v, want ErrNotFound", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := rs.Reauthenticate(canceled, digest(1), later, later); err == nil {
		t.Error("Reauthenticate with a canceled context succeeded")
	}
	if err := st.Revoke(ctx, digest(1), "logout", later); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	want.RevokedAt, want.RevokeReason = later, "logout"
	if err := rs.Reauthenticate(ctx, digest(1), later, later); !errors.Is(err, session.ErrRevoked) {
		t.Errorf("Reauthenticate(revoked) = %v, want ErrRevoked", err)
	}
	check("Reauthenticate(revoked)")
}

// txReauthenticate checks [session.ReauthTxStore.ReauthenticateTx] the
// way txRevoke checks RevokeTx.
func txReauthenticate(t *testing.T, st session.Store) {
	t.Helper()
	rs, ok := st.(session.ReauthTxStore)
	if !ok {
		t.Skip("store does not implement session.ReauthTxStore")
	}
	ctx := t.Context()
	want := create(t, st, 1, "alice")
	q := newFakeQuerier(t)
	at := base().Add(time.Minute)
	if viaQuerier(t, "ReauthenticateTx", rs.ReauthenticateTx(ctx, q, digest(1), at, at)) {
		if d := diff(get(t, st, 1), want); d != "" {
			t.Errorf("ReauthenticateTx failed but the session changed: the store wrote outside the Querier: %s", d)
		}
		return
	}
	want.AuthAt, want.MFAAt = at, at
	if d := diff(get(t, st, 1), want); d != "" {
		t.Errorf("after ReauthenticateTx: %s", d)
	}
	if err := rs.ReauthenticateTx(ctx, q, digest(9), at, at); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("ReauthenticateTx(unknown) = %v, want ErrNotFound", err)
	}
}

// byID checks [session.IDStore.ByID].
func byID(t *testing.T, st session.Store) {
	t.Helper()
	is, ok := st.(session.IDStore)
	if !ok {
		t.Skip("store does not implement session.IDStore")
	}
	ctx := t.Context()
	create(t, st, 1, "alice")
	want := create(t, st, 2, "bob")
	got, err := is.ByID(ctx, want.ID)
	if err != nil {
		t.Fatalf("ByID: %v", err)
	}
	if d := diff(got, want); d != "" {
		t.Errorf("ByID: %s", d)
	}
	got.Data["tenant"] = "changed"
	if get(t, st, 2).Data["tenant"] != "t2" {
		t.Error("changing a session returned by ByID changed the stored one")
	}
	at := base().Add(time.Hour)
	if err := st.Revoke(ctx, digest(2), "logout", at); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	got, err = is.ByID(ctx, want.ID)
	if err != nil || !got.RevokedAt.Equal(at) {
		t.Errorf("ByID(revoked) = RevokedAt %v, %v; want %v, nil", got.RevokedAt, err, at)
	}
	if _, err := is.ByID(ctx, "ses009"); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("ByID(unknown) = %v, want ErrNotFound", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := is.ByID(canceled, want.ID); err == nil {
		t.Error("ByID with a canceled context succeeded")
	}
}

// purgeRetained checks [session.RetentionStore.PurgeRetained].
func purgeRetained(t *testing.T, st session.Store) {
	t.Helper()
	rs, ok := st.(session.RetentionStore)
	if !ok {
		t.Skip("store does not implement session.RetentionStore")
	}
	ctx := t.Context()
	cut := base().Add(48 * time.Hour)
	live := cut.Add(time.Hour)
	rows := []struct {
		i             int
		expires, seen time.Time
		revoked       time.Time // zero: not revoked
		gone          bool
	}{
		{i: 1, expires: live, seen: live},
		{i: 2, expires: cut, seen: live, gone: true},
		{i: 3, expires: live, seen: cut.Add(-time.Hour), gone: true},
		{i: 4, expires: live, seen: live, revoked: cut.Add(time.Second)},
		{i: 5, expires: live, seen: live, revoked: cut.Add(-time.Hour), gone: true},
		{i: 6, expires: live, seen: live, revoked: cut.Add(-2 * time.Hour), gone: true},
	}
	for _, r := range rows {
		s := sample(r.i, "alice")
		s.ExpiresAt, s.LastSeenAt = r.expires, r.seen
		if err := st.Create(ctx, s, digest(r.i), secret(r.i)); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if r.revoked.IsZero() {
			continue
		}
		if err := st.Revoke(ctx, digest(r.i), "logout", r.revoked); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
	}
	n, err := rs.PurgeRetained(ctx, cut.Add(-time.Hour), cut, cut.Add(-time.Hour))
	if err != nil {
		t.Fatalf("PurgeRetained: %v", err)
	}
	if n != 4 {
		t.Errorf("PurgeRetained = %d, want 4", n)
	}
	for _, r := range rows {
		_, _, err := st.ByDigest(ctx, digest(r.i))
		if gone := errors.Is(err, session.ErrNotFound); gone != r.gone {
			t.Errorf("session %d: after PurgeRetained ByDigest error %v, want deleted %v", r.i, err, r.gone)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := rs.PurgeRetained(canceled, cut, cut, cut); err == nil {
		t.Error("PurgeRetained with a canceled context succeeded")
	}
}
