package sessiontest

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

// Run checks the store returned by newStore against the [session.Store]
// contract, in subtests. When the store also implements
// [session.TxStore], [session.ScopeStore], [session.ReauthStore],
// [session.ReauthTxStore], [session.IDStore],
// [session.ReportStore], [session.ReportTxStore] or
// [session.RetentionStore], their contracts are checked too (see below);
// otherwise those subtests are skipped.
//
// The transactional checks need no database: they pass a Querier whose
// every statement fails. A store that writes through it must therefore
// fail, and leave nothing behind outside the (never started) transaction;
// a store that ignores it is checked like the plain methods. The suite
// cannot check that a successful write through the Querier is visible
// through ByDigestTx: test that against your real database driver. newStore must return a new, empty store on
// each call, and should register its cleanup with t.Cleanup.
func Run(t *testing.T, newStore func(t *testing.T) session.Store) {
	t.Helper()
	checks := []struct {
		name string
		fn   func(t *testing.T, st session.Store)
	}{
		{"RoundTrip", roundTrip},
		{"ZeroValues", zeroValues},
		{"Duplicate", duplicate},
		{"NotFound", notFound},
		{"Touch", touch},
		{"Revoke", revoke},
		{"RevokeConcurrent", revokeConcurrent},
		{"RevokeID", revokeID},
		{"RevokeUser", revokeUser},
		{"List", list},
		{"Purge", purge},
		{"Copies", copies},
		{"Canceled", canceled},
		{"TxCreate", txCreate},
		{"TxRevoke", txRevoke},
		{"TxRevokeIDUser", txRevokeIDUser},
		{"Scope", scope},
		{"Reauthenticate", reauthenticate},
		{"TxReauthenticate", txReauthenticate},
		{"ByID", byID},
		{"RevokeIDReport", revokeIDReport},
		{"TxRevokeIDReport", txRevokeIDReport},
		{"PurgeRetained", purgeRetained},
	}
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			t.Helper()
			c.fn(t, newStore(t))
		})
	}
}

// base returns the creation time of the first sample session.
func base() time.Time { return time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) }

// sample returns sample session number i of user.
func sample(i int, user string) session.Session {
	created := base().Add(time.Duration(i) * time.Second)
	return session.Session{
		ID:         fmt.Sprintf("ses%03d", i),
		UserID:     user,
		Method:     "password",
		Provider:   "",
		AuthAt:     created,
		MFAAt:      created.Add(time.Second),
		Limited:    i%2 == 1,
		CreatedAt:  created,
		LastSeenAt: created.Add(2 * time.Second),
		ExpiresAt:  created.Add(12 * time.Hour),
		IP:         "192.0.2.10",
		UserAgent:  "Example/1.0",
		Data:       map[string]string{"tenant": fmt.Sprintf("t%d", i)},
	}
}

// digest returns the sample digest of session i.
func digest(i int) []byte { return bytes.Repeat([]byte{byte(i), 0x5a}, 16) }

// secret returns the sample CSRF secret of session i.
func secret(i int) []byte { return bytes.Repeat([]byte{0xc3, byte(i)}, 16) }

// create stores sample session i of user, failing the test on error.
func create(t *testing.T, st session.Store, i int, user string) session.Session {
	t.Helper()
	s := sample(i, user)
	if err := st.Create(t.Context(), s, digest(i), secret(i)); err != nil {
		t.Fatalf("Create(%s): %v", s.ID, err)
	}
	return s
}

// get returns the session stored under digest(i), failing on error.
func get(t *testing.T, st session.Store, i int) session.Session {
	t.Helper()
	s, _, err := st.ByDigest(t.Context(), digest(i))
	if err != nil {
		t.Fatalf("ByDigest(%d): %v", i, err)
	}
	return s
}

// diff returns a description of how got differs from want, or "".
func diff(got, want session.Session) string {
	type field struct {
		name      string
		got, want any
		equal     bool
	}
	fields := []field{
		{"ID", got.ID, want.ID, got.ID == want.ID},
		{"UserID", got.UserID, want.UserID, got.UserID == want.UserID},
		{"Method", got.Method, want.Method, got.Method == want.Method},
		{"Provider", got.Provider, want.Provider, got.Provider == want.Provider},
		{"AuthAt", got.AuthAt, want.AuthAt, got.AuthAt.Equal(want.AuthAt)},
		{"MFAAt", got.MFAAt, want.MFAAt, got.MFAAt.Equal(want.MFAAt)},
		{"Limited", got.Limited, want.Limited, got.Limited == want.Limited},
		{"CreatedAt", got.CreatedAt, want.CreatedAt, got.CreatedAt.Equal(want.CreatedAt)},
		{"LastSeenAt", got.LastSeenAt, want.LastSeenAt, got.LastSeenAt.Equal(want.LastSeenAt)},
		{"ExpiresAt", got.ExpiresAt, want.ExpiresAt, got.ExpiresAt.Equal(want.ExpiresAt)},
		{"IP", got.IP, want.IP, got.IP == want.IP},
		{"UserAgent", got.UserAgent, want.UserAgent, got.UserAgent == want.UserAgent},
		{"Data", got.Data, want.Data, maps.Equal(got.Data, want.Data)},
		{"RevokedAt", got.RevokedAt, want.RevokedAt, got.RevokedAt.Equal(want.RevokedAt)},
		{"RevokeReason", got.RevokeReason, want.RevokeReason, got.RevokeReason == want.RevokeReason},
	}
	for _, f := range fields {
		if !f.equal {
			return fmt.Sprintf("%s = %v, want %v", f.name, f.got, f.want)
		}
	}
	return ""
}

func roundTrip(t *testing.T, st session.Store) {
	t.Helper()
	want := create(t, st, 1, "alice")
	got, sec, err := st.ByDigest(t.Context(), digest(1))
	if err != nil {
		t.Fatalf("ByDigest: %v", err)
	}
	if d := diff(got, want); d != "" {
		t.Errorf("ByDigest: %s", d)
	}
	if !bytes.Equal(sec, secret(1)) {
		t.Errorf("ByDigest CSRF secret = %x, want %x", sec, secret(1))
	}
}

func zeroValues(t *testing.T, st session.Store) {
	t.Helper()
	want := session.Session{ID: "ses000", UserID: "alice", CreatedAt: base(), LastSeenAt: base(), ExpiresAt: base().Add(time.Hour), AuthAt: base()}
	if err := st.Create(t.Context(), want, digest(0), secret(0)); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got := get(t, st, 0)
	if d := diff(got, want); d != "" {
		t.Errorf("ByDigest: %s", d)
	}
	if !got.MFAAt.IsZero() || !got.RevokedAt.IsZero() {
		t.Errorf("zero times not kept zero: MFAAt %v, RevokedAt %v", got.MFAAt, got.RevokedAt)
	}
}

func duplicate(t *testing.T, st session.Store) {
	t.Helper()
	create(t, st, 1, "alice")
	sameDigest := sample(2, "alice")
	if err := st.Create(t.Context(), sameDigest, digest(1), secret(2)); !errors.Is(err, session.ErrDuplicate) {
		t.Errorf("Create with a stored digest = %v, want ErrDuplicate", err)
	}
	sameID := sample(1, "alice")
	if err := st.Create(t.Context(), sameID, digest(3), secret(3)); !errors.Is(err, session.ErrDuplicate) {
		t.Errorf("Create with a stored ID = %v, want ErrDuplicate", err)
	}
}

func notFound(t *testing.T, st session.Store) {
	t.Helper()
	ctx := t.Context()
	create(t, st, 1, "alice")
	at := base().Add(time.Minute)
	if _, _, err := st.ByDigest(ctx, digest(9)); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("ByDigest(unknown) = %v, want ErrNotFound", err)
	}
	if err := st.Touch(ctx, digest(9), at); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("Touch(unknown) = %v, want ErrNotFound", err)
	}
	if err := st.Revoke(ctx, digest(9), "logout", at); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("Revoke(unknown) = %v, want ErrNotFound", err)
	}
	if err := st.RevokeID(ctx, "alice", "ses009", "logout", at); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("RevokeID(unknown) = %v, want ErrNotFound", err)
	}
}

func touch(t *testing.T, st session.Store) {
	t.Helper()
	s := create(t, st, 1, "alice")
	later := s.LastSeenAt.Add(time.Minute)
	if err := st.Touch(t.Context(), digest(1), later); err != nil {
		t.Fatalf("Touch: %v", err)
	}
	if got := get(t, st, 1).LastSeenAt; !got.Equal(later) {
		t.Errorf("LastSeenAt after Touch = %v, want %v", got, later)
	}
	if err := st.Touch(t.Context(), digest(1), s.LastSeenAt); err != nil {
		t.Fatalf("Touch(earlier): %v", err)
	}
	if got := get(t, st, 1).LastSeenAt; !got.Equal(later) {
		t.Errorf("LastSeenAt after an earlier Touch = %v, want it kept at %v", got, later)
	}
}

func revoke(t *testing.T, st session.Store) {
	t.Helper()
	create(t, st, 1, "alice")
	first := base().Add(time.Hour)
	if err := st.Revoke(t.Context(), digest(1), "logout", first); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := st.Revoke(t.Context(), digest(1), "again", first.Add(time.Minute)); !errors.Is(err, session.ErrRevoked) {
		t.Fatalf("Revoke(revoked) = %v, want ErrRevoked", err)
	}
	got := get(t, st, 1)
	if !got.RevokedAt.Equal(first) || got.RevokeReason != "logout" {
		t.Errorf("after two revocations: RevokedAt %v, RevokeReason %q; want %v, %q", got.RevokedAt, got.RevokeReason, first, "logout")
	}
}

// revokeConcurrent checks that of many simultaneous Revoke calls on one
// session exactly one succeeds and the others report ErrRevoked.
func revokeConcurrent(t *testing.T, st session.Store) {
	t.Helper()
	create(t, st, 1, "alice")
	const n = 16
	at := base().Add(time.Hour)
	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			errs[i] = st.Revoke(context.Background(), digest(1), fmt.Sprintf("r%d", i), at)
		})
	}
	close(start)
	wg.Wait()
	wins := 0
	for _, err := range errs {
		switch {
		case err == nil:
			wins++
		case !errors.Is(err, session.ErrRevoked):
			t.Errorf("concurrent Revoke = %v, want nil or ErrRevoked", err)
		}
	}
	if wins != 1 {
		t.Errorf("%d concurrent Revoke calls succeeded, want exactly 1", wins)
	}
}

func revokeID(t *testing.T, st session.Store) {
	t.Helper()
	ctx := t.Context()
	create(t, st, 1, "alice")
	at := base().Add(time.Hour)
	if err := st.RevokeID(ctx, "bob", "ses001", "logout", at); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("RevokeID by another user = %v, want ErrNotFound", err)
	}
	if got := get(t, st, 1); !got.RevokedAt.IsZero() {
		t.Fatal("RevokeID by another user revoked the session")
	}
	if err := st.RevokeID(ctx, "alice", "ses001", "remote", at); err != nil {
		t.Fatalf("RevokeID: %v", err)
	}
	if err := st.RevokeID(ctx, "alice", "ses001", "again", at.Add(time.Minute)); err != nil {
		t.Fatalf("RevokeID(revoked) = %v, want nil", err)
	}
	if got := get(t, st, 1); !got.RevokedAt.Equal(at) || got.RevokeReason != "remote" {
		t.Errorf("RevokedAt %v, RevokeReason %q; want %v, %q", got.RevokedAt, got.RevokeReason, at, "remote")
	}
}

// revokeIDReport checks [session.ReportStore], including that exactly one
// of concurrent calls reports the revocation.
func revokeIDReport(t *testing.T, st session.Store) {
	t.Helper()
	rs, ok := st.(session.ReportStore)
	if !ok {
		t.Skip("store does not implement session.ReportStore")
	}
	ctx := t.Context()
	create(t, st, 1, "alice")
	at := base().Add(time.Hour)
	if got, err := rs.RevokeIDReport(ctx, "bob", "ses001", "logout", at); got || !errors.Is(err, session.ErrNotFound) {
		t.Errorf("RevokeIDReport by another user = %v, %v, want false, ErrNotFound", got, err)
	}
	if got := get(t, st, 1); !got.RevokedAt.IsZero() {
		t.Fatal("RevokeIDReport by another user revoked the session")
	}
	const n = 8
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
	)
	for range n {
		wg.Go(func() {
			revoked, err := rs.RevokeIDReport(ctx, "alice", "ses001", "remote", at)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Errorf("concurrent RevokeIDReport: %v", err)
			}
			if revoked {
				wins++
			}
		})
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("%d concurrent RevokeIDReport calls reported true, want exactly 1", wins)
	}
	if got, err := rs.RevokeIDReport(ctx, "alice", "ses001", "again", at.Add(time.Minute)); got || err != nil {
		t.Errorf("RevokeIDReport(revoked) = %v, %v, want false, nil", got, err)
	}
	if got := get(t, st, 1); !got.RevokedAt.Equal(at) || got.RevokeReason != "remote" {
		t.Errorf("RevokedAt %v, RevokeReason %q; want %v, %q", got.RevokedAt, got.RevokeReason, at, "remote")
	}
}

// txRevokeIDReport checks [session.ReportTxStore].
func txRevokeIDReport(t *testing.T, st session.Store) {
	t.Helper()
	rs, ok := st.(session.ReportTxStore)
	if !ok {
		t.Skip("store does not implement session.ReportTxStore")
	}
	ctx := t.Context()
	create(t, st, 1, "alice")
	q := newFakeQuerier(t)
	at := base().Add(time.Minute)
	got, err := rs.RevokeIDReportTx(ctx, q, "alice", "ses001", "logout", at)
	if viaQuerier(t, "RevokeIDReportTx", err) {
		if got || !get(t, st, 1).RevokedAt.IsZero() {
			t.Error("RevokeIDReportTx failed but reported or made a revocation")
		}
		return
	}
	if !got || get(t, st, 1).RevokedAt.IsZero() {
		t.Errorf("RevokeIDReportTx = %v, want true and a revoked session", got)
	}
	if got, err := rs.RevokeIDReportTx(ctx, q, "alice", "ses001", "again", at); got || err != nil {
		t.Errorf("second RevokeIDReportTx = %v, %v, want false, nil", got, err)
	}
	if _, err := rs.RevokeIDReportTx(ctx, q, "bob", "ses001", "logout", at); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("RevokeIDReportTx(other user's session) = %v, want ErrNotFound", err)
	}
}

func revokeUser(t *testing.T, st session.Store) {
	t.Helper()
	ctx := t.Context()
	for i := 1; i <= 3; i++ {
		create(t, st, i, "alice")
	}
	create(t, st, 4, "bob")
	at := base().Add(time.Hour)
	if err := st.Revoke(ctx, digest(3), "logout", at); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	n, err := st.RevokeUser(ctx, "alice", "ses002", "password", at.Add(time.Minute))
	if err != nil {
		t.Fatalf("RevokeUser: %v", err)
	}
	if n != 1 {
		t.Errorf("RevokeUser = %d, want 1 (one revoked already, one kept)", n)
	}
	wantReason := map[int]string{1: "password", 2: "", 3: "logout", 4: ""}
	for i := 1; i <= 4; i++ {
		if got := get(t, st, i).RevokeReason; got != wantReason[i] {
			t.Errorf("session %d: RevokeReason %q, want %q", i, got, wantReason[i])
		}
	}
	n, err = st.RevokeUser(ctx, "alice", "", "all", at.Add(2*time.Minute))
	if err != nil || n != 1 {
		t.Errorf("RevokeUser(no exception) = %d, %v; want 1, nil", n, err)
	}
}

func list(t *testing.T, st session.Store) {
	t.Helper()
	ctx := t.Context()
	// Created out of order; listed by CreatedAt.
	for _, i := range []int{3, 1, 2} {
		create(t, st, i, "alice")
	}
	create(t, st, 4, "bob")
	if err := st.Revoke(ctx, digest(2), "logout", base().Add(time.Hour)); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	got, err := st.List(ctx, "alice")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var ids []string
	for i := range got {
		ids = append(ids, got[i].ID)
	}
	if fmt.Sprint(ids) != "[ses001 ses003]" {
		t.Errorf("List IDs = %v, want [ses001 ses003]", ids)
	}
	if len(got) == 2 {
		if d := diff(got[0], sample(1, "alice")); d != "" {
			t.Errorf("List[0]: %s", d)
		}
	}
	if got, err := st.List(ctx, "nobody"); err != nil || len(got) != 0 {
		t.Errorf("List(nobody) = %v, %v; want none", got, err)
	}
}

func purge(t *testing.T, st session.Store) {
	t.Helper()
	ctx := t.Context()
	now := base().Add(13 * time.Hour)
	idleBefore := now.Add(-30 * time.Minute)
	rows := []struct {
		i      int
		mutate func(*session.Session)
		gone   bool
	}{
		{1, func(s *session.Session) { s.LastSeenAt = now.Add(-time.Minute); s.ExpiresAt = now.Add(time.Hour) }, false},
		{2, func(s *session.Session) { s.LastSeenAt = now.Add(-time.Minute); s.ExpiresAt = now }, true},
		{3, func(s *session.Session) { s.LastSeenAt = idleBefore; s.ExpiresAt = now.Add(time.Hour) }, true},
		{4, func(s *session.Session) { s.LastSeenAt = now.Add(-time.Minute); s.ExpiresAt = now.Add(time.Hour) }, true}, // revoked below
	}
	for _, r := range rows {
		s := sample(r.i, "alice")
		r.mutate(&s)
		if err := st.Create(ctx, s, digest(r.i), secret(r.i)); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}
	if err := st.Revoke(ctx, digest(4), "logout", now.Add(-time.Hour)); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	n, err := st.Purge(ctx, now, idleBefore)
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if n != 3 {
		t.Errorf("Purge = %d, want 3", n)
	}
	for _, r := range rows {
		_, _, err := st.ByDigest(ctx, digest(r.i))
		if gone := errors.Is(err, session.ErrNotFound); gone != r.gone {
			t.Errorf("session %d: after Purge ByDigest error %v, want deleted %v", r.i, err, r.gone)
		}
	}
}

func copies(t *testing.T, st session.Store) {
	t.Helper()
	s := sample(1, "alice")
	sec := secret(1)
	if err := st.Create(t.Context(), s, digest(1), sec); err != nil {
		t.Fatalf("Create: %v", err)
	}
	s.Data["tenant"] = "changed"
	sec[0] ^= 0xff
	got, gotSec, err := st.ByDigest(t.Context(), digest(1))
	if err != nil {
		t.Fatalf("ByDigest: %v", err)
	}
	if got.Data["tenant"] != "t1" || !bytes.Equal(gotSec, secret(1)) {
		t.Fatal("the store kept a reference to the caller's Data or CSRF secret")
	}
	got.Data["tenant"] = "changed"
	gotSec[0] ^= 0xff
	again, againSec, err := st.ByDigest(t.Context(), digest(1))
	if err != nil {
		t.Fatalf("ByDigest: %v", err)
	}
	if again.Data["tenant"] != "t1" || !bytes.Equal(againSec, secret(1)) {
		t.Error("changing a returned session changed the stored one")
	}
	listed, err := st.List(t.Context(), "alice")
	if err != nil || len(listed) != 1 {
		t.Fatalf("List = %v, %v", listed, err)
	}
	listed[0].Data["tenant"] = "changed"
	if get(t, st, 1).Data["tenant"] != "t1" {
		t.Error("changing a listed session changed the stored one")
	}
}

func canceled(t *testing.T, st session.Store) {
	t.Helper()
	create(t, st, 1, "alice")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	at := base().Add(time.Hour)
	if err := st.Create(ctx, sample(2, "alice"), digest(2), secret(2)); err == nil {
		t.Error("Create with a canceled context succeeded")
	}
	if _, _, err := st.ByDigest(ctx, digest(1)); err == nil {
		t.Error("ByDigest with a canceled context succeeded")
	}
	if err := st.Touch(ctx, digest(1), at); err == nil {
		t.Error("Touch with a canceled context succeeded")
	}
	if err := st.Revoke(ctx, digest(1), "logout", at); err == nil {
		t.Error("Revoke with a canceled context succeeded")
	}
	if err := st.RevokeID(ctx, "alice", "ses001", "logout", at); err == nil {
		t.Error("RevokeID with a canceled context succeeded")
	}
	if _, err := st.RevokeUser(ctx, "alice", "", "logout", at); err == nil {
		t.Error("RevokeUser with a canceled context succeeded")
	}
	if _, err := st.List(ctx, "alice"); err == nil {
		t.Error("List with a canceled context succeeded")
	}
	if _, err := st.Purge(ctx, at, at); err == nil {
		t.Error("Purge with a canceled context succeeded")
	}
}

// errFakeQuerier is what fakeQuerier's methods fail with.
var errFakeQuerier = errors.New("sessiontest: fake querier used")

// fakeQuerier is a [session.Querier] that needs no database: it counts
// its calls and every one fails with errFakeQuerier, through a database/sql
// connector whose connections refuse all statements (no driver is
// registered or imported). A store that writes through it therefore fails
// with that error and leaves nothing behind; a store that ignores it (an
// in-memory one) succeeds.
type fakeQuerier struct {
	db    *sql.DB
	mu    sync.Mutex
	calls int
}

func newFakeQuerier(t *testing.T) *fakeQuerier {
	t.Helper()
	db := sql.OpenDB(failConnector{})
	t.Cleanup(func() { _ = db.Close() })
	return &fakeQuerier{db: db}
}

func (f *fakeQuerier) use() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
}

// ExecContext implements [session.Querier]; it always fails.
func (f *fakeQuerier) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	f.use()
	res, err := f.db.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("exec: %w", err)
	}
	return res, nil
}

// QueryContext implements [session.Querier]; it always fails.
func (f *fakeQuerier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	f.use()
	rows, err := f.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	return rows, nil
}

// QueryRowContext implements [session.Querier]; scanning its row fails.
func (f *fakeQuerier) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	f.use()
	return f.db.QueryRowContext(ctx, query, args...)
}

// failConnector hands out connections whose statements all fail with
// errFakeQuerier.
type failConnector struct{}

// Connect implements [driver.Connector].
func (failConnector) Connect(context.Context) (driver.Conn, error) { return failConn{}, nil }

// Driver implements [driver.Connector].
func (failConnector) Driver() driver.Driver { return failDriver{} }

type failDriver struct{}

// Open implements [driver.Driver].
func (failDriver) Open(string) (driver.Conn, error) { return failConn{}, nil }

type failConn struct{}

// Prepare implements [driver.Conn]; it always fails.
func (failConn) Prepare(string) (driver.Stmt, error) { return nil, errFakeQuerier }

// Close implements [driver.Conn].
func (failConn) Close() error { return nil }

// Begin implements [driver.Conn]; it always fails.
func (failConn) Begin() (driver.Tx, error) { return nil, errFakeQuerier }

// viaQuerier classifies the error of a Tx method called with a
// fakeQuerier: false when the store ignored q (err is nil), true when it
// used q and failed with its error. Anything else is a test failure.
func viaQuerier(t *testing.T, name string, err error) bool {
	t.Helper()
	switch {
	case err == nil:
		return false
	case errors.Is(err, errFakeQuerier):
		return true
	}
	t.Fatalf("%s: %v, want nil or an error wrapping the querier's", name, err)
	return false
}

// txStore returns st as a [session.TxStore], skipping the test if it is
// not one.
func txStore(t *testing.T, st session.Store) session.TxStore {
	t.Helper()
	ts, ok := st.(session.TxStore)
	if !ok {
		t.Skip("store does not implement session.TxStore")
	}
	return ts
}

// txCreate checks CreateTx and ByDigestTx: either the store writes
// through q, and then nothing may appear outside it when q fails, or it
// ignores q and behaves like Create.
func txCreate(t *testing.T, st session.Store) {
	t.Helper()
	ts := txStore(t, st)
	ctx := t.Context()
	q := newFakeQuerier(t)
	want := sample(1, "alice")
	used := viaQuerier(t, "CreateTx", ts.CreateTx(ctx, q, want, digest(1), secret(1)))
	if used {
		if _, _, err := st.ByDigest(ctx, digest(1)); !errors.Is(err, session.ErrNotFound) {
			t.Errorf("ByDigest after a failed CreateTx = %v, want ErrNotFound: the store wrote outside the Querier", err)
		}
		if q.calls == 0 {
			t.Error("CreateTx failed with the Querier's error without calling it")
		}
		return
	}
	got, sec, err := ts.ByDigestTx(ctx, q, digest(1))
	if viaQuerier(t, "ByDigestTx", err) {
		t.Fatal("CreateTx ignored the Querier but ByDigestTx used it")
	}
	if d := diff(got, want); d != "" {
		t.Errorf("ByDigestTx: %s", d)
	}
	if !bytes.Equal(sec, secret(1)) {
		t.Errorf("ByDigestTx CSRF secret = %x, want %x", sec, secret(1))
	}
	if err := ts.CreateTx(ctx, q, sample(2, "alice"), digest(1), secret(2)); !errors.Is(err, session.ErrDuplicate) {
		t.Errorf("CreateTx with a stored digest = %v, want ErrDuplicate", err)
	}
	if _, _, err := ts.ByDigestTx(ctx, q, digest(9)); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("ByDigestTx(unknown) = %v, want ErrNotFound", err)
	}
}

// txRevoke checks RevokeTx, including that exactly one revocation wins.
func txRevoke(t *testing.T, st session.Store) {
	t.Helper()
	ts := txStore(t, st)
	ctx := t.Context()
	create(t, st, 1, "alice")
	q := newFakeQuerier(t)
	at := base().Add(time.Minute)
	used := viaQuerier(t, "RevokeTx", ts.RevokeTx(ctx, q, digest(1), "rotated", at))
	got := get(t, st, 1)
	if used {
		if !got.RevokedAt.IsZero() {
			t.Error("RevokeTx failed but the session is revoked: the store wrote outside the Querier")
		}
		return
	}
	if !got.RevokedAt.Equal(at) || got.RevokeReason != "rotated" {
		t.Errorf("after RevokeTx: RevokedAt %v, RevokeReason %q", got.RevokedAt, got.RevokeReason)
	}
	if err := ts.RevokeTx(ctx, q, digest(1), "again", at.Add(time.Minute)); !errors.Is(err, session.ErrRevoked) {
		t.Errorf("second RevokeTx = %v, want ErrRevoked", err)
	}
	if err := ts.RevokeTx(ctx, q, digest(9), "x", at); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("RevokeTx(unknown) = %v, want ErrNotFound", err)
	}
}

// txRevokeIDUser checks RevokeIDTx and RevokeUserTx.
func txRevokeIDUser(t *testing.T, st session.Store) {
	t.Helper()
	ts := txStore(t, st)
	ctx := t.Context()
	create(t, st, 1, "alice")
	create(t, st, 2, "alice")
	create(t, st, 3, "bob")
	q := newFakeQuerier(t)
	at := base().Add(time.Minute)

	used := viaQuerier(t, "RevokeIDTx", ts.RevokeIDTx(ctx, q, "alice", "ses001", "logout", at))
	if used {
		if !get(t, st, 1).RevokedAt.IsZero() {
			t.Error("RevokeIDTx failed but the session is revoked: the store wrote outside the Querier")
		}
	} else {
		if got := get(t, st, 1); got.RevokedAt.IsZero() {
			t.Error("RevokeIDTx did not revoke the session")
		}
		if err := ts.RevokeIDTx(ctx, q, "bob", "ses002", "logout", at); !errors.Is(err, session.ErrNotFound) {
			t.Errorf("RevokeIDTx(other user's session) = %v, want ErrNotFound", err)
		}
	}

	n, err := ts.RevokeUserTx(ctx, q, "alice", "", "reset", at)
	if viaQuerier(t, "RevokeUserTx", err) {
		if !get(t, st, 2).RevokedAt.IsZero() {
			t.Error("RevokeUserTx failed but a session is revoked: the store wrote outside the Querier")
		}
		return
	}
	if n < 1 || get(t, st, 2).RevokedAt.IsZero() {
		t.Errorf("RevokeUserTx = %d, session 2 revoked %v", n, !get(t, st, 2).RevokedAt.IsZero())
	}
	if !get(t, st, 3).RevokedAt.IsZero() {
		t.Error("RevokeUserTx revoked another user's session")
	}
}

// scope checks [session.ScopeStore.RevokeScope] and that Scope is kept.
func scope(t *testing.T, st session.Store) {
	t.Helper()
	ss, ok := st.(session.ScopeStore)
	if !ok {
		t.Skip("store does not implement session.ScopeStore")
	}
	ctx := t.Context()
	for i, sc := range []string{"link-1", "link-1", "link-2", ""} {
		s := sample(i+1, "alice")
		s.Scope = sc
		if err := st.Create(ctx, s, digest(i+1), secret(i+1)); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}
	if got := get(t, st, 1).Scope; got != "link-1" {
		t.Errorf("Scope = %q, want link-1", got)
	}
	at := base().Add(time.Minute)
	if n, err := ss.RevokeScope(ctx, "link-1", "link revoked", at); err != nil || n != 2 {
		t.Fatalf("RevokeScope = %d, %v, want 2, nil", n, err)
	}
	for i, revoked := range []bool{true, true, false, false} {
		got := get(t, st, i+1)
		if gotRevoked := !got.RevokedAt.IsZero(); gotRevoked != revoked {
			t.Errorf("session %d revoked = %v, want %v", i+1, gotRevoked, revoked)
		}
	}
	if got := get(t, st, 1); got.RevokeReason != "link revoked" {
		t.Errorf("RevokeReason = %q, want \"link revoked\"", got.RevokeReason)
	}
	if n, err := ss.RevokeScope(ctx, "link-1", "again", at); err != nil || n != 0 {
		t.Errorf("second RevokeScope = %d, %v, want 0, nil", n, err)
	}
	if n, err := ss.RevokeScope(ctx, "none", "x", at); err != nil || n != 0 {
		t.Errorf("RevokeScope(unknown) = %d, %v, want 0, nil", n, err)
	}
}
