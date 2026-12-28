package webapitest_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

func TestMemoryStoreChangeRecord(t *testing.T) {
	t.Parallel()
	webapitest.RunChangeRecord(t, func(*testing.T) webapitest.Seeder { return &webapitest.MemoryStore{} })
}

// A store without identity linking is checked for the other writes only.
func TestChangeRecordWithoutIdentities(t *testing.T) {
	t.Parallel()
	webapitest.RunChangeRecord(t, func(*testing.T) webapitest.Seeder {
		return struct{ webapitest.Seeder }{&webapitest.MemoryStore{}}
	})
}

// A store that records the event and does not support the check passes.
func TestChangeRecordWithoutAChangeCheck(t *testing.T) {
	t.Parallel()
	webapitest.RunChangeRecord(t, func(*testing.T) webapitest.Seeder { return ignoring{&webapitest.MemoryStore{}} })
}

// rewrite is a store that changes the context of each write on the way to the
// MemoryStore.
type rewrite struct {
	*webapitest.MemoryStore
	ctx func(context.Context) context.Context
}

func (s rewrite) ReplacePasswordHash(ctx context.Context, id, old, fresh string) (bool, error) {
	return s.MemoryStore.ReplacePasswordHash(s.ctx(ctx), id, old, fresh)
}

func (s rewrite) BeginTOTP(ctx context.Context, id string, secret []byte) error {
	return s.MemoryStore.BeginTOTP(s.ctx(ctx), id, secret)
}

func (s rewrite) EnableTOTP(ctx context.Context, id string, secret []byte, step int64, codes [][]byte) (bool, error) {
	return s.MemoryStore.EnableTOTP(s.ctx(ctx), id, secret, step, codes)
}

func (s rewrite) DisableTOTP(ctx context.Context, id string) error {
	return s.MemoryStore.DisableTOTP(s.ctx(ctx), id)
}

func (s rewrite) ReplaceRecoveryCodes(ctx context.Context, id string, codes [][]byte) error {
	return s.MemoryStore.ReplaceRecoveryCodes(s.ctx(ctx), id, codes)
}

func (s rewrite) UseRecoveryCode(ctx context.Context, id, code string, digest []byte) (bool, error) {
	return s.MemoryStore.UseRecoveryCode(s.ctx(ctx), id, code, digest)
}

func (s rewrite) CreateFederated(ctx context.Context, c oidc.Claims) (webapi.User, error) {
	return s.MemoryStore.CreateFederated(s.ctx(ctx), c)
}

func (s rewrite) LinkIdentity(ctx context.Context, id, iss, sub string) error {
	return s.MemoryStore.LinkIdentity(s.ctx(ctx), id, iss, sub)
}

func (s rewrite) UnlinkIdentity(ctx context.Context, id, iss, sub string) error {
	return s.MemoryStore.UnlinkIdentity(s.ctx(ctx), id, iss, sub)
}

// changed returns ctx with its record, if any, replaced by what f makes of it.
func changed(f func(webapi.ChangeRecord) webapi.ChangeRecord) func(context.Context) context.Context {
	return func(ctx context.Context) context.Context {
		record, ok := webapi.ChangeRecordFrom(ctx)
		if !ok {
			return ctx
		}
		return webapi.ContextWithChangeRecord(ctx, f(record))
	}
}

// eager records before anything else is done with the write, and then leaves
// the write without a record.
func eager(ctx context.Context) context.Context {
	if record, ok := webapi.ChangeRecordFrom(ctx); ok {
		_ = record(ctx, nil, webapi.Stored{})
	}
	return webapi.ContextWithChangeRecord(ctx, nil)
}

// noop records also when the write turns out to change nothing.
type noop struct{ *webapitest.MemoryStore }

func (s noop) ReplacePasswordHash(ctx context.Context, id, old, fresh string) (bool, error) {
	won, err := s.MemoryStore.ReplacePasswordHash(ctx, id, old, fresh)
	if record, ok := webapi.ChangeRecordFrom(ctx); ok && err == nil && !won {
		err = record(ctx, nil, webapi.Stored{})
	}
	return won, err
}

// Each broken store must fail the suite. A failing subtest fails its parent,
// so it runs in a test process of its own.
func TestChangeRecordFailsBrokenStores(t *testing.T) {
	t.Parallel()
	wrap := func(f func(context.Context) context.Context) func() webapitest.Seeder {
		return func() webapitest.Seeder { return rewrite{MemoryStore: &webapitest.MemoryStore{}, ctx: f} }
	}
	const env = "WEBAPITEST_BROKEN_RECORD_STORE"
	all := []string{
		"ReplacePasswordHash", "BeginTOTP", "EnableTOTP", "DisableTOTP", "ReplaceRecoveryCodes",
		"LinkIdentity", "UnlinkIdentity", "UseRecoveryCode", "CreateFederated",
	}
	for _, tc := range []struct {
		name  string
		store func() webapitest.Seeder
		// writes whose subtest sub must fail.
		writes []string
		sub    string
	}{
		{"never calls", wrap(func(ctx context.Context) context.Context {
			return webapi.ContextWithChangeRecord(ctx, nil)
		}), all, "stored"},
		{
			"calls for a no-op", func() webapitest.Seeder { return noop{&webapitest.MemoryStore{}} },
			[]string{"ReplacePasswordHash"},
			"refused_by_the_comparison",
		},
		{"ignores the error", wrap(changed(func(record webapi.ChangeRecord) webapi.ChangeRecord {
			return func(ctx context.Context, q session.TxQuerier, s webapi.Stored) error {
				_ = record(ctx, q, s)
				return nil
			}
		})), all, "failing_record"},
		{"records before the check", wrap(eager), []string{
			"ReplacePasswordHash", "BeginTOTP", "EnableTOTP", "DisableTOTP", "ReplaceRecoveryCodes",
			"LinkIdentity", "UnlinkIdentity",
		}, "refused_by_the_check"},
		{"never runs the callbacks", wrap(changed(func(record webapi.ChangeRecord) webapi.ChangeRecord {
			return func(ctx context.Context, _ session.TxQuerier, s webapi.Stored) error {
				return record(ctx, session.NewTxQuerier(nil, func(func()) {}), s)
			}
		})), all, "stored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if os.Getenv(env) != "" {
				webapitest.RunChangeRecord(t, func(*testing.T) webapitest.Seeder { return tc.store() })
				return
			}
			run := "^TestChangeRecordFailsBrokenStores$/^" + strings.ReplaceAll(tc.name, " ", "_") + "$"
			//nolint:gosec // this test binary, with fixed arguments
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run="+run, "-test.v")
			cmd.Env = append(os.Environ(), env+"=1")
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("the suite passed:\n%s", out)
			}
			for _, write := range tc.writes {
				want := "--- FAIL: TestChangeRecordFailsBrokenStores/" + strings.ReplaceAll(tc.name, " ", "_") + "/" + write + "/" + tc.sub
				if !strings.Contains(string(out), want) {
					t.Errorf("no %q in the output", want)
				}
			}
		})
	}
}
