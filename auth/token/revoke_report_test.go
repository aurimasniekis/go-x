package token_test

import (
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
)

// noReportStore hides the revoke report methods of a transactional store.
type noReportStore struct{ token.TxStore[testScope] }

func TestRevokeReport(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		revoke func(t *testing.T, m *token.Manager[testScope], id string) (bool, error)
	}{
		{"plain", func(t *testing.T, m *token.Manager[testScope], id string) (bool, error) {
			t.Helper()
			return m.RevokeReport(t.Context(), id)
		}},
		{"tx", func(t *testing.T, m *token.Manager[testScope], id string) (bool, error) {
			t.Helper()
			return m.RevokeReportTx(t.Context(), nil, id)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			_, rec := e.issue(t, token.IssueInput[testScope]{TTL: time.Hour})
			e.clock.Advance(2 * time.Hour) // expired, never revoked
			for _, want := range []bool{true, false} {
				got, err := c.revoke(t, e.m, rec.ID)
				if err != nil || got != want {
					t.Errorf("revoke = %t, %v; want %t", got, err, want)
				}
				if ev := e.audit.last(t); ev.Type != token.EventRevoked || ev.TokenID != rec.ID {
					t.Errorf("audit = %+v", ev)
				}
			}
			got, err := c.revoke(t, e.m, "missing")
			if got || !errors.Is(err, token.ErrNotFound) {
				t.Errorf("revoke(missing) = %t, %v; want ErrNotFound", got, err)
			}
		})
	}
}

func TestRevokeReportUnsupported(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, rec := e.issue(t, token.IssueInput[testScope]{})
	cases := []struct {
		name  string
		store token.Store[testScope]
		want  error // of RevokeReportTx
	}{
		{"plain store", plainStore{e.store}, token.ErrTxUnsupported},
		{"tx store", noReportStore{e.store}, token.ErrRevokeReportUnsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, err := token.NewManager(testFormat, c.store)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.RevokeReport(t.Context(), rec.ID); !errors.Is(err, token.ErrRevokeReportUnsupported) {
				t.Errorf("RevokeReport = %v, want ErrRevokeReportUnsupported", err)
			}
			if _, err := m.RevokeReportTx(t.Context(), nil, rec.ID); !errors.Is(err, c.want) {
				t.Errorf("RevokeReportTx = %v, want %v", err, c.want)
			}
			if got, err := m.Get(t.Context(), rec.ID); err != nil || got.Revoked() {
				t.Errorf("a refused call revoked the token: %v", err)
			}
		})
	}
}

func TestIssueExpiresAt(t *testing.T) {
	t.Parallel()
	never := []token.Option{token.WithNeverExpires(true)}
	cases := []struct {
		name    string
		opts    []token.Option
		after   time.Duration // ExpiresAt minus the manager's now
		ttl     time.Duration
		never   bool
		wantErr bool
	}{
		{name: "within bounds", after: 2 * time.Hour},
		{name: "min", after: token.DefaultMinTTL},
		{name: "max", after: token.DefaultMaxTTL},
		{name: "below min", after: token.DefaultMinTTL - 1, wantErr: true},
		{name: "above max", after: token.DefaultMaxTTL + 1, wantErr: true},
		{name: "now", after: 0, wantErr: true},
		{name: "past", after: -time.Hour, wantErr: true},
		{name: "with TTL", after: time.Hour, ttl: time.Hour, wantErr: true},
		{name: "with never", opts: never, after: time.Hour, never: true, wantErr: true},
		{name: "custom bounds above", opts: []token.Option{token.WithTTLBounds(time.Second, time.Hour), token.WithDefaultTTL(time.Minute)}, after: 2 * time.Hour, wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, c.opts...)
			at := e.clock.Now().Add(c.after)
			in := token.IssueInput[testScope]{ExpiresAt: at, TTL: c.ttl, NeverExpires: c.never}
			for name, issue := range map[string]func() (token.Record[testScope], error){
				"Issue": func() (token.Record[testScope], error) {
					_, rec, err := e.m.Issue(t.Context(), in)
					return rec, err
				},
				"IssueTx": func() (token.Record[testScope], error) {
					_, rec, err := e.m.IssueTx(t.Context(), nil, in)
					return rec, err
				},
			} {
				rec, err := issue()
				if c.wantErr {
					if !errors.Is(err, token.ErrInvalidTTL) {
						t.Errorf("%s = %v, want ErrInvalidTTL", name, err)
					}
				} else if err != nil || !rec.ExpiresAt.Equal(at) {
					t.Errorf("%s: ExpiresAt = %v, %v; want %v", name, rec.ExpiresAt, err, at)
				}
			}
		})
	}
}

func TestIssueExpiresAtChild(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, parent := e.issue(t, token.IssueInput[testScope]{TTL: time.Hour})
	at := e.clock.Now().Add(30 * time.Minute)
	if _, child := e.issue(t, token.IssueInput[testScope]{ParentID: parent.ID, ExpiresAt: at}); !child.ExpiresAt.Equal(at) {
		t.Errorf("child ExpiresAt = %v, want %v", child.ExpiresAt, at)
	}
	// Past the parent's expiry it is refused, not cut back like the default TTL.
	_, _, err := e.m.Issue(t.Context(), token.IssueInput[testScope]{ParentID: parent.ID, ExpiresAt: parent.ExpiresAt.Add(time.Minute)})
	if !errors.Is(err, token.ErrInvalidParent) {
		t.Errorf("Issue past the parent = %v, want ErrInvalidParent", err)
	}
}
