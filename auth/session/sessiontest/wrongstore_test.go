package sessiontest_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/session/sessiontest"
)

// wrongStore writes outside the Querier and then fails through it: the
// bug the transactional checks exist to catch.
type wrongStore struct{ *session.MemoryStore }

func (s wrongStore) CreateTx(ctx context.Context, q session.Querier, ss session.Session, d, c []byte) error {
	if err := s.Create(ctx, ss, d, c); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, "INSERT")
	return err
}

func (s wrongStore) RevokeTx(ctx context.Context, q session.Querier, d []byte, r string, at time.Time) error {
	if err := s.Revoke(ctx, d, r, at); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, "UPDATE")
	return err
}

func (s wrongStore) RevokeIDTx(ctx context.Context, q session.Querier, u, id, r string, at time.Time) error {
	if err := s.RevokeID(ctx, u, id, r, at); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, "UPDATE")
	return err
}

func (s wrongStore) RevokeUserTx(ctx context.Context, q session.Querier, u, e, r string, at time.Time) (int64, error) {
	if _, err := s.RevokeUser(ctx, u, e, r, at); err != nil {
		return 0, err
	}
	_, err := q.ExecContext(ctx, "UPDATE")
	return 0, err
}

func (s wrongStore) ReauthenticateTx(ctx context.Context, q session.Querier, d []byte, authAt, mfaAt time.Time) error {
	if err := s.Reauthenticate(ctx, d, authAt, mfaAt); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, "UPDATE")
	return err
}

const childEnv = "SESSIONTEST_WRONG_STORE_CHILD"

// TestWrongStoreChild is the suite run that must fail; it only runs as
// the child of TestWrongStoreIsFlagged.
func TestWrongStoreChild(t *testing.T) {
	t.Parallel()
	if os.Getenv(childEnv) == "" {
		t.Skip("runs only as a child of TestWrongStoreIsFlagged")
	}
	sessiontest.Run(t, func(*testing.T) session.Store { return wrongStore{session.NewMemoryStore()} })
}

// TestWrongStoreIsFlagged checks that the suite reports a store that
// writes outside its Querier. It runs the suite in a child process
// because a failing suite fails its *testing.T.
func TestWrongStoreIsFlagged(t *testing.T) {
	t.Parallel()
	//nolint:gosec // re-runs this test binary with a fixed flag
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWrongStoreChild$")
	cmd.Env = append(os.Environ(), childEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("suite passed a store that writes outside the Querier:\n%s", out)
	}
	for _, want := range []string{
		"the store wrote outside the Querier",
		"ByDigest after a failed CreateTx",
		"RevokeTx failed but the session is revoked",
		"RevokeIDTx failed but the session is revoked",
		"RevokeUserTx failed but a session is revoked",
		"ReauthenticateTx failed but the session changed",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}
