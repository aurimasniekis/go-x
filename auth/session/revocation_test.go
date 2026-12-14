package session_test

import (
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auth/session"
)

func TestRevocationsMatching(t *testing.T) {
	t.Parallel()
	target := session.WatchTarget{UserID: "alice", SessionID: "s1", Scopes: []string{"link-1"}}
	tests := []struct {
		name string
		rev  session.Revocation
		want bool
	}{
		{"all", session.Revocation{All: true}, true},
		{"session", session.Revocation{SessionID: "s1"}, true},
		{"other session", session.Revocation{SessionID: "s2"}, false},
		{"user", session.Revocation{UserID: "alice"}, true},
		{"other user", session.Revocation{UserID: "bob"}, false},
		{"scope", session.Revocation{Scope: "link-1"}, true},
		{"other scope", session.Revocation{Scope: "link-2"}, false},
		{"empty", session.Revocation{}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var r session.Revocations // the zero value is usable
			w := r.Watch(target, r.Generation())
			defer w.Close()
			before := r.Generation()
			r.Notify(tc.rev)
			if got := signaled(w); got != tc.want {
				t.Errorf("signaled = %v, want %v", got, tc.want)
			}
			if r.Generation() != before+1 {
				t.Errorf("generation = %d, want %d", r.Generation(), before+1)
			}
		})
	}
}

func TestRevocationsCoalesce(t *testing.T) {
	t.Parallel()
	r := session.NewRevocations()
	w := r.Watch(session.WatchTarget{UserID: "a"}, 0)
	defer w.Close()
	for range 100 {
		r.Notify(session.Revocation{UserID: "a"})
	}
	if !signaled(w) {
		t.Fatal("no signal")
	}
	if signaled(w) {
		t.Error("a burst left more than one pending signal")
	}
}

func TestRevocationsStaleGeneration(t *testing.T) {
	t.Parallel()
	r := session.NewRevocations()
	gen := r.Generation()
	r.Notify(session.Revocation{UserID: "someone else"})
	stale := r.Watch(session.WatchTarget{UserID: "a"}, gen)
	defer stale.Close()
	if !signaled(stale) {
		t.Error("watch with a stale generation not signaled")
	}
	fresh := r.Watch(session.WatchTarget{UserID: "a"}, r.Generation())
	defer fresh.Close()
	if signaled(fresh) {
		t.Error("watch with the current generation signaled")
	}
}

func TestRevocationsClose(t *testing.T) {
	t.Parallel()
	r := session.NewRevocations()
	w := r.Watch(session.WatchTarget{UserID: "a"}, 0)
	if r.Active() != 1 {
		t.Fatalf("Active = %d, want 1", r.Active())
	}
	w.Close()
	w.Close() // idempotent
	if r.Active() != 0 {
		t.Errorf("Active after Close = %d, want 0", r.Active())
	}
	r.Notify(session.Revocation{All: true})
	if signaled(w) {
		t.Error("closed watch signaled")
	}
	var nilRevs *session.Revocations
	if nilRevs.Generation() != 0 {
		t.Error("nil Revocations generation != 0")
	}
}

// Many watchers that nobody reads must not block Notify, and Notify, Watch,
// Close and receiving may run concurrently (run with -race).
func TestRevocationsManyWatchersRace(t *testing.T) {
	t.Parallel()
	const watchers, notifiers = 200, 8
	r := session.NewRevocations()
	idle := make([]*session.StreamWatch, watchers)
	for i := range idle {
		idle[i] = r.Watch(session.WatchTarget{UserID: "alice"}, 0)
	}
	var wg sync.WaitGroup
	for range notifiers {
		wg.Go(func() {
			for range 50 {
				r.Notify(session.Revocation{UserID: "alice"})
			}
		})
	}
	for range 8 {
		wg.Go(func() {
			for range 50 {
				w := r.Watch(session.WatchTarget{UserID: "alice"}, r.Generation())
				signaled(w)
				w.Close()
			}
		})
	}
	wg.Wait()
	for i, w := range idle {
		if !signaled(w) {
			t.Fatalf("watcher %d not woken", i)
		}
		w.Close()
	}
	if got := r.Generation(); got != notifiers*50 {
		t.Errorf("generation = %d, want %d", got, notifiers*50)
	}
	if r.Active() != 0 {
		t.Errorf("Active = %d, want 0", r.Active())
	}
}

func TestManagerWatchRevocation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		revoke func(t *testing.T, e *env, tok string, s session.Session)
	}{
		{"Revoke", func(t *testing.T, e *env, tok string, _ session.Session) {
			t.Helper()
			if err := e.m.Revoke(t.Context(), tok, ""); err != nil {
				t.Fatal(err)
			}
		}},
		{"RevokeID", func(t *testing.T, e *env, _ string, s session.Session) {
			t.Helper()
			if err := e.m.RevokeID(t.Context(), s.UserID, s.ID, ""); err != nil {
				t.Fatal(err)
			}
		}},
		{"RevokeUser", func(t *testing.T, e *env, _ string, s session.Session) {
			t.Helper()
			if _, err := e.m.RevokeUser(t.Context(), s.UserID, "", ""); err != nil {
				t.Fatal(err)
			}
		}},
		{"RevokeScope", func(t *testing.T, e *env, _ string, s session.Session) {
			t.Helper()
			if n, err := e.m.RevokeScope(t.Context(), s.Scope, ""); err != nil || n != 1 {
				t.Fatalf("= %d, %v", n, err)
			}
		}},
		{"Rotate", func(t *testing.T, e *env, tok string, _ session.Session) {
			t.Helper()
			if _, _, err := e.m.Rotate(t.Context(), tok, session.RotateInput{}); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, session.WithRevocations(session.NewRevocations()))
			tok, _ := e.create(t, session.CreateInput{Scope: "link-1"})
			bob, _ := e.create(t, session.CreateInput{UserID: "bob", Scope: "link-2"})
			s, err := e.m.Authenticate(t.Context(), tok)
			if err != nil {
				t.Fatal(err)
			}
			sb, err := e.m.Authenticate(t.Context(), bob)
			if err != nil {
				t.Fatal(err)
			}
			w, wb := e.m.Watch(s), e.m.Watch(sb)
			defer w.Close()
			defer wb.Close()
			if signaled(w) || signaled(wb) {
				t.Fatal("signaled before any revocation")
			}
			tc.revoke(t, e, tok, s)
			if !signaled(w) {
				t.Error("watch of the revoked session not signaled")
			}
			if signaled(wb) {
				t.Error("watch of an unrelated session signaled")
			}
			// The signal means "check again": the session is now refused.
			if _, err := e.m.Validate(t.Context(), tok); err == nil {
				t.Error("session still valid after revoke")
			}
		})
	}
}

// A revocation that lands between Authenticate and Watch is not missed.
func TestManagerWatchMissedRevocation(t *testing.T) {
	t.Parallel()
	e := newEnv(t, session.WithRevocations(session.NewRevocations()))
	tok, _ := e.create(t, session.CreateInput{})
	s, err := e.m.Authenticate(t.Context(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.RevokeUser(t.Context(), "carol", "", ""); err != nil { // unrelated, still bumps the generation
		t.Fatal(err)
	}
	w := e.m.Watch(s)
	defer w.Close()
	if !signaled(w) {
		t.Error("revocation between Authenticate and Watch was missed")
	}
}

func TestManagerWatchWithoutRevocations(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, s := e.create(t, session.CreateInput{})
	w := e.m.Watch(s)
	w.Close()
	w.Close()
	if signaled(w) {
		t.Error("inert watch signaled")
	}
}

func TestRevokeFailureSendsNoSignal(t *testing.T) {
	t.Parallel()
	revs := session.NewRevocations()
	e := newEnv(t, session.WithRevocations(revs))
	gen := revs.Generation()
	if err := e.m.RevokeID(t.Context(), "alice", "nope", ""); err == nil {
		t.Fatal("RevokeID of an unknown session succeeded")
	}
	if revs.Generation() != gen {
		t.Error("failed revoke notified")
	}
}
