package session_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

// stepStore is a MemoryStore that runs a hook around the calls of a
// rotation and can fail them, so that another call lands exactly there.
type stepStore struct {
	*session.MemoryStore
	// hook runs at the named step; it is nil while a test sets up.
	hook func(step string)
	// createErr is returned by Create after it stored the session.
	createErr error
	// revokeErrs are returned by the next Revoke calls, nil meaning
	// that the call goes through.
	revokeErrs []error
	// hang makes Revoke calls after the first block until ctx ends.
	hang    bool
	revokes int
}

func (st *stepStore) step(name string) {
	if h := st.hook; h != nil {
		h(name)
	}
}

func (st *stepStore) ByDigest(ctx context.Context, d []byte) (session.Session, []byte, error) {
	st.step("before lookup")
	s, secret, err := st.MemoryStore.ByDigest(ctx, d)
	st.step("after lookup")
	return s, secret, err
}

func (st *stepStore) Create(ctx context.Context, s session.Session, d, secret []byte) error {
	st.step("before create")
	if err := st.MemoryStore.Create(ctx, s, d, secret); err != nil {
		return err
	}
	st.step("after create")
	return st.createErr
}

func (st *stepStore) Revoke(ctx context.Context, d []byte, reason string, at time.Time) error {
	st.step("before revoke")
	st.revokes++
	if st.hang && st.revokes > 1 {
		<-ctx.Done()
		return ctx.Err()
	}
	if len(st.revokeErrs) > 0 {
		err := st.revokeErrs[0]
		st.revokeErrs = st.revokeErrs[1:]
		if err != nil {
			return err
		}
	}
	err := st.MemoryStore.Revoke(ctx, d, reason, at)
	st.step("after revoke")
	return err
}

// stepEnv is a manager over a stepStore with one session of alice.
type stepEnv struct {
	m     *session.Manager
	st    *stepStore
	audit *auditLog
	tok   string
	old   session.Session
}

func newStepEnv(t *testing.T) *stepEnv {
	t.Helper()
	e := &stepEnv{st: &stepStore{MemoryStore: session.NewMemoryStore()}, audit: &auditLog{}}
	clock := newClock()
	m, err := session.NewManager(e.st, session.WithClock(clock.Now), session.WithAudit(e.audit.hook))
	if err != nil {
		t.Fatal(err)
	}
	e.m = m
	e.tok, e.old, err = m.Create(t.Context(), session.CreateInput{UserID: "alice", Scope: "link"})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// once runs f the first time the store reaches step, and reports at the
// end of the test if it never did.
func (e *stepEnv) once(t *testing.T, step string, f func()) {
	t.Helper()
	done := false
	e.st.hook = func(name string) {
		if name != step || done {
			return
		}
		done = true
		e.st.hook = nil
		f()
	}
	t.Cleanup(func() {
		if !done {
			t.Errorf("step %q never reached", step)
		}
	})
}

// live returns the IDs of alice's unrevoked sessions.
func (e *stepEnv) live(t *testing.T) []string {
	t.Helper()
	list, err := e.st.List(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(list))
	for i := range list {
		ids = append(ids, list[i].ID)
	}
	return ids
}

func TestRotateRevokedAtEachStep(t *testing.T) {
	t.Parallel()
	revokes := map[string]func(*stepEnv) error{
		"RevokeUser": func(e *stepEnv) error {
			_, err := e.m.RevokeUser(context.Background(), "alice", "", "password")
			return err
		},
		"RevokeScope": func(e *stepEnv) error {
			_, err := e.m.RevokeScope(context.Background(), "link", "password")
			return err
		},
	}
	steps := []string{"before lookup", "after lookup", "before create", "after create", "before revoke", "after revoke"}
	for name, revoke := range revokes {
		for _, step := range steps {
			t.Run(name+" "+step, func(t *testing.T) {
				t.Parallel()
				e := newStepEnv(t)
				e.once(t, step, func() {
					if err := revoke(e); err != nil {
						t.Errorf("revoke: %v", err)
					}
				})
				tok, _, err := e.m.Rotate(t.Context(), e.tok, session.RotateInput{MFA: true})
				switch {
				case step == "after revoke":
					// The rotation is complete: it returns a token, already dead.
					if err != nil {
						t.Fatalf("Rotate = %v", err)
					}
					if _, err := e.m.Validate(t.Context(), tok); !errors.Is(err, session.ErrUnauthorized) {
						t.Errorf("new token = %v, want ErrUnauthorized", err)
					}
				case !errors.Is(err, session.ErrUnauthorized) || tok != "":
					t.Errorf("Rotate = %q, %v; want ErrUnauthorized and no token", tok, err)
				}
				if got := e.live(t); len(got) != 0 {
					t.Errorf("live sessions = %v, want none", got)
				}
			})
		}
	}
}

func TestRotateRevokedByOwnerAtEachStep(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"after lookup", "after create", "before revoke"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			e := newStepEnv(t)
			e.once(t, step, func() {
				if err := e.m.RevokeID(context.Background(), "alice", e.old.ID, ""); err != nil {
					t.Errorf("RevokeID: %v", err)
				}
			})
			if _, _, err := e.m.Rotate(t.Context(), e.tok, session.RotateInput{}); !errors.Is(err, session.ErrUnauthorized) {
				t.Errorf("Rotate = %v, want ErrUnauthorized", err)
			}
			if got := e.live(t); len(got) != 0 {
				t.Errorf("live sessions = %v, want none", got)
			}
		})
	}
}

func TestRotateDuringRotate(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"after lookup", "before create", "after create", "before revoke"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			e := newStepEnv(t)
			var winner session.Session
			e.once(t, step, func() {
				var err error
				if _, winner, err = e.m.Rotate(context.Background(), e.tok, session.RotateInput{}); err != nil {
					t.Errorf("inner Rotate = %v", err)
				}
			})
			tok, _, err := e.m.Rotate(t.Context(), e.tok, session.RotateInput{})
			if !errors.Is(err, session.ErrUnauthorized) || tok != "" {
				t.Errorf("outer Rotate = %q, %v; want ErrUnauthorized", tok, err)
			}
			if got := e.live(t); !slices.Equal(got, []string{winner.ID}) {
				t.Errorf("live sessions = %v, want only %s", got, winner.ID)
			}
		})
	}
}

func TestRotateStoreFailures(t *testing.T) {
	t.Parallel()
	errDiscard := errors.New("discard failed")
	cases := []struct {
		name  string
		setup func(e *stepEnv)
		want  []error
		// orphan says that the replacement could not be revoked.
		orphan bool
	}{
		{name: "create applied then failed", setup: func(e *stepEnv) { e.st.createErr = errStore }, want: []error{errStore}},
		{
			name: "create and discard failed", setup: func(e *stepEnv) {
				e.st.createErr, e.st.revokeErrs = errStore, []error{errDiscard}
			}, want: []error{errStore, errDiscard}, orphan: true,
		},
		{name: "revoke failed", setup: func(e *stepEnv) { e.st.revokeErrs = []error{errStore} }, want: []error{errStore}},
		{
			name: "revoke and discard failed", setup: func(e *stepEnv) {
				e.st.revokeErrs = []error{errStore, errDiscard}
			}, want: []error{errStore, errDiscard}, orphan: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newStepEnv(t)
			tc.setup(e)
			tok, _, err := e.m.Rotate(t.Context(), e.tok, session.RotateInput{})
			for _, want := range tc.want {
				if !errors.Is(err, want) {
					t.Errorf("Rotate = %v, want %v", err, want)
				}
			}
			if tok != "" || errors.Is(err, session.ErrUnauthorized) {
				t.Errorf("Rotate = %q, %v; want no token and a store error", tok, err)
			}
			if _, err := e.m.Validate(t.Context(), e.tok); err != nil {
				t.Errorf("old session = %v, want still live", err)
			}
			want := 1
			if tc.orphan {
				want = 2
			}
			if got := e.live(t); len(got) != want {
				t.Errorf("live sessions = %v, want %d", got, want)
			}
		})
	}
}

func TestRotateRefusedDiscardFailureIsAudited(t *testing.T) {
	t.Parallel()
	e := newStepEnv(t)
	errDiscard := errors.New("discard failed")
	e.st.revokeErrs = []error{session.ErrRevoked, errDiscard}
	_, _, err := e.m.Rotate(t.Context(), e.tok, session.RotateInput{})
	if err != session.ErrUnauthorized { //nolint:errorlint // documented as unwrapped
		t.Errorf("Rotate = %v, want ErrUnauthorized unwrapped", err)
	}
	if got := e.audit.last(); got.Type != session.EventRejected || !errors.Is(got.Err, errDiscard) {
		t.Errorf("audit = %+v", got)
	}
}

// A store that retries a write whose reply was lost reports a duplicate
// for this call's own session.
func TestRotateDuplicateOfOwnWrite(t *testing.T) {
	t.Parallel()
	e := newStepEnv(t)
	e.st.createErr = session.ErrDuplicate
	if _, _, err := e.m.Rotate(t.Context(), e.tok, session.RotateInput{}); !errors.Is(err, session.ErrDuplicate) {
		t.Errorf("Rotate = %v, want ErrDuplicate", err)
	}
	if got := e.live(t); !slices.Equal(got, []string{e.old.ID}) {
		t.Errorf("live sessions = %v, want only %s", got, e.old.ID)
	}
}

// otherStore reports a duplicate without writing: what it then returns
// under the digest is another session.
type otherStore struct {
	*session.MemoryStore
	lookupErr error
	created   bool
	revokes   int
}

func (st *otherStore) Create(ctx context.Context, s session.Session, d, secret []byte) error {
	if !st.created {
		st.created = true
		return st.MemoryStore.Create(ctx, s, d, secret)
	}
	other := s.Clone()
	other.ID = "other"
	if err := st.MemoryStore.Create(ctx, other, d, []byte("another secret")); err != nil {
		return err
	}
	return session.ErrDuplicate
}

func (st *otherStore) ByDigest(ctx context.Context, d []byte) (session.Session, []byte, error) {
	s, secret, err := st.MemoryStore.ByDigest(ctx, d)
	if s.ID == "other" && st.lookupErr != nil {
		return session.Session{}, nil, st.lookupErr
	}
	return s, secret, err
}

func (st *otherStore) Revoke(ctx context.Context, d []byte, reason string, at time.Time) error {
	st.revokes++
	return st.MemoryStore.Revoke(ctx, d, reason, at)
}

func TestRotateDuplicateLeavesOtherSession(t *testing.T) {
	t.Parallel()
	for name, lookupErr := range map[string]error{"another secret": nil, "lookup fails": errStore, "not stored": session.ErrNotFound} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &otherStore{MemoryStore: session.NewMemoryStore(), lookupErr: lookupErr}
			m, err := session.NewManager(st)
			if err != nil {
				t.Fatal(err)
			}
			tok, _, err := m.Create(t.Context(), session.CreateInput{UserID: "alice"})
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = m.Rotate(t.Context(), tok, session.RotateInput{})
			if !errors.Is(err, session.ErrDuplicate) || errors.Is(err, errStore) != errors.Is(lookupErr, errStore) {
				t.Errorf("Rotate = %v", err)
			}
			if st.revokes != 0 {
				t.Errorf("revokes = %d, want none", st.revokes)
			}
		})
	}
}

// A new session that is already revoked, or not stored, needs no cleanup.
func TestRotateNothingToDiscard(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]error{"revoked": session.ErrRevoked, "not found": session.ErrNotFound} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newStepEnv(t)
			e.st.revokeErrs = []error{errStore, gone}
			_, _, err := e.m.Rotate(t.Context(), e.tok, session.RotateInput{})
			if !errors.Is(err, errStore) || errors.Is(err, gone) {
				t.Errorf("Rotate = %v, want only the revoke error", err)
			}
		})
	}
}

func TestRotateDiscardIsBounded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newStepEnv(t)
		e.st.revokeErrs, e.st.hang = []error{errStore}, true
		start := time.Now()
		_, _, err := e.m.Rotate(t.Context(), e.tok, session.RotateInput{})
		if !errors.Is(err, errStore) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Rotate = %v, want the revoke error and a deadline", err)
		}
		if got := time.Since(start); got != 5*time.Second {
			t.Errorf("Rotate took %v, want 5s", got)
		}
	})
}

// betweenStore runs a hook after its first RevokeUser.
type betweenStore struct {
	*session.MemoryStore
	between func()
}

func (st *betweenStore) RevokeUser(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error) {
	n, err := st.MemoryStore.RevokeUser(ctx, userID, exceptID, reason, at)
	if f := st.between; f != nil {
		st.between = nil
		f()
	}
	return n, err
}

// Keeping a session while it rotates keeps nothing: the replacement has
// another ID. Rotate reports success all the same.
func TestRevokeUserExceptRotating(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, m *session.Manager, tok string, err error) {
		t.Helper()
		if err != nil || tok == "" {
			t.Fatalf("Rotate = %q, %v; want a token", tok, err)
		}
		if _, err := m.Validate(t.Context(), tok); !errors.Is(err, session.ErrUnauthorized) {
			t.Errorf("new token = %v, want ErrUnauthorized", err)
		}
		if list, err := m.List(t.Context(), "alice"); err != nil || len(list) != 0 {
			t.Errorf("live sessions = %v, %v; want none", list, err)
		}
	}
	for _, step := range []string{"after create", "before revoke"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			e := newStepEnv(t)
			e.once(t, step, func() {
				if _, err := e.m.RevokeUser(context.Background(), "alice", e.old.ID, ""); err != nil {
					t.Errorf("RevokeUser: %v", err)
				}
			})
			tok, _, err := e.m.Rotate(t.Context(), e.tok, session.RotateInput{})
			check(t, e.m, tok, err)
		})
	}
	t.Run("rotation between the two store calls", func(t *testing.T) {
		t.Parallel()
		st := &betweenStore{MemoryStore: session.NewMemoryStore()}
		m, err := session.NewManager(st)
		if err != nil {
			t.Fatal(err)
		}
		old, s, err := m.Create(t.Context(), session.CreateInput{UserID: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		var (
			tok       string
			rotateErr error
		)
		st.between = func() {
			tok, _, rotateErr = m.Rotate(context.Background(), old, session.RotateInput{})
		}
		if _, err := m.RevokeUser(t.Context(), "alice", s.ID, ""); err != nil {
			t.Fatal(err)
		}
		check(t, m, tok, rotateErr)
	})
}

func TestRotateCanceled(t *testing.T) {
	t.Parallel()
	cases := []struct {
		step string
		// rotated says that the rotation was past its last write.
		rotated bool
	}{
		{step: "before lookup"},
		{step: "after lookup"},
		{step: "after create"},
		{step: "before revoke"},
		{step: "after revoke", rotated: true},
	}
	for _, tc := range cases {
		t.Run(tc.step, func(t *testing.T) {
			t.Parallel()
			e := newStepEnv(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e.once(t, tc.step, cancel)
			tok, s, err := e.m.Rotate(ctx, e.tok, session.RotateInput{})
			want := e.old.ID
			if tc.rotated {
				want = s.ID
				if err != nil || tok == "" {
					t.Fatalf("Rotate = %v, want success", err)
				}
			} else if !errors.Is(err, context.Canceled) || tok != "" {
				t.Fatalf("Rotate = %q, %v; want context.Canceled", tok, err)
			}
			if got := e.live(t); !slices.Equal(got, []string{want}) {
				t.Errorf("live sessions = %v, want only %s", got, want)
			}
		})
	}
}

// snapshotStore revokes many sessions as one SQL statement under READ
// COMMITTED can: it misses the sessions inserted while it runs.
type snapshotStore struct {
	*session.MemoryStore
	// during runs once, inside the next RevokeUser or RevokeScope, after
	// the sessions it will revoke were chosen.
	during func()
	// failSecond fails every call after the first.
	failSecond error
	calls      int
}

func (st *snapshotStore) statement(ctx context.Context, reason string, at time.Time) (int64, error) {
	st.calls++
	if st.calls > 1 && st.failSecond != nil {
		return 0, st.failSecond
	}
	list, err := st.List(ctx, "alice")
	if err != nil {
		return 0, err
	}
	if f := st.during; f != nil {
		st.during = nil
		f()
	}
	var n int64
	for i := range list {
		revoked, err := st.RevokeIDReport(ctx, "alice", list[i].ID, reason, at)
		if err != nil {
			return n, err
		}
		if revoked {
			n++
		}
	}
	return n, nil
}

func (st *snapshotStore) RevokeUser(ctx context.Context, _, _, reason string, at time.Time) (int64, error) {
	return st.statement(ctx, reason, at)
}

func (st *snapshotStore) RevokeScope(ctx context.Context, _, reason string, at time.Time) (int64, error) {
	return st.statement(ctx, reason, at)
}

func TestRevokeManyFindsReplacementInsertedMeanwhile(t *testing.T) {
	t.Parallel()
	calls := map[string]func(*session.Manager, session.TxQuerier) (int64, error){
		"RevokeUser": func(m *session.Manager, _ session.TxQuerier) (int64, error) {
			return m.RevokeUser(context.Background(), "alice", "", "password")
		},
		"RevokeUserTx": func(m *session.Manager, q session.TxQuerier) (int64, error) {
			return m.RevokeUserTx(context.Background(), q, "alice", "", "password")
		},
		"RevokeScope": func(m *session.Manager, _ session.TxQuerier) (int64, error) {
			return m.RevokeScope(context.Background(), "link", "password")
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &snapshotStore{MemoryStore: session.NewMemoryStore()}
			// RevokeUserTx goes through MemoryStore's RevokeUserTx, which
			// would skip the override.
			var store session.Store = st
			if name == "RevokeUserTx" {
				store = snapshotTxStore{st}
			}
			m, err := session.NewManager(store)
			if err != nil {
				t.Fatal(err)
			}
			tok, _, err := m.Create(t.Context(), session.CreateInput{UserID: "alice", Scope: "link"})
			if err != nil {
				t.Fatal(err)
			}
			st.during = func() {
				if _, _, err := m.Rotate(context.Background(), tok, session.RotateInput{}); err != nil {
					t.Errorf("Rotate = %v", err)
				}
			}
			n, err := call(m, session.NewTxQuerier(nil, nil))
			if err != nil || n != 1 {
				t.Errorf("revoked = %d, %v; want the replacement", n, err)
			}
			list, err := m.List(t.Context(), "alice")
			if err != nil || len(list) != 0 {
				t.Errorf("live sessions = %v, %v; want none", list, err)
			}
		})
	}
}

// snapshotTxStore routes RevokeUserTx through the snapshot statement.
type snapshotTxStore struct{ *snapshotStore }

func (st snapshotTxStore) RevokeUserTx(ctx context.Context, _ session.Querier, userID, exceptID, reason string, at time.Time) (int64, error) {
	return st.RevokeUser(ctx, userID, exceptID, reason, at)
}

func TestRevokeManySecondCallFails(t *testing.T) {
	t.Parallel()
	calls := map[string]func(*session.Manager) (int64, error){
		"RevokeUser": func(m *session.Manager) (int64, error) {
			return m.RevokeUser(context.Background(), "alice", "", "")
		},
		"RevokeScope": func(m *session.Manager) (int64, error) {
			return m.RevokeScope(context.Background(), "link", "")
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			audit := &auditLog{}
			st := &snapshotStore{MemoryStore: session.NewMemoryStore(), failSecond: errStore}
			m, err := session.NewManager(st, session.WithAudit(audit.hook))
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := m.Create(t.Context(), session.CreateInput{UserID: "alice", Scope: "link"}); err != nil {
				t.Fatal(err)
			}
			n, err := call(m)
			if n != 1 || !errors.Is(err, errStore) {
				t.Errorf("revoked = %d, %v; want 1 and the store error", n, err)
			}
			if got := audit.last(); got.Count != 1 || !errors.Is(got.Err, errStore) {
				t.Errorf("audit = %+v", got)
			}
		})
	}
}
