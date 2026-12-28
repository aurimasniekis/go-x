package webapitest_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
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

// rowStore writes the identities and the recovery codes under a lock of their
// own table, without locking the account: what a store with row locks does.
// The record runs under that lock, before the MemoryStore writes, so another
// write of the account is not held back by it. It does not support the
// ChangeCheck.
type rowStore struct {
	*webapitest.MemoryStore
	identities, codes *sync.Mutex
}

// tx records and then writes under the lock of one table. A write that changes
// nothing has no record.
func (s rowStore) tx(ctx context.Context, table *sync.Mutex, changes func() bool, write func(context.Context) error) error {
	table.Lock()
	defer table.Unlock()
	if record, ok := webapi.ChangeRecordFrom(ctx); ok && changes() {
		var committed []func()
		q := session.NewTxQuerier(nil, func(f func()) { committed = append(committed, f) })
		if err := record(ctx, q, webapi.Stored{}); err != nil {
			return err
		}
		defer func() {
			for _, f := range committed {
				f()
			}
		}()
	}
	return write(webapi.ContextWithChangeRecord(webapi.ContextWithChangeCheck(ctx, nil), nil))
}

func (s rowStore) ReplaceRecoveryCodes(ctx context.Context, id string, codes [][]byte) error {
	return s.tx(ctx, s.codes, func() bool { return true }, func(ctx context.Context) error {
		return s.MemoryStore.ReplaceRecoveryCodes(ctx, id, codes)
	})
}

func (s rowStore) LinkIdentity(ctx context.Context, id, iss, sub string) error {
	free := func() bool {
		_, err := s.UserByIdentity(ctx, iss, sub)
		return errors.Is(err, webapi.ErrNotFound)
	}
	return s.tx(ctx, s.identities, free, func(ctx context.Context) error {
		return s.MemoryStore.LinkIdentity(ctx, id, iss, sub)
	})
}

// A store that does not lock the account for the writes of other tables
// passes.
func TestChangeRecordWithRowLocks(t *testing.T) {
	t.Parallel()
	webapitest.RunChangeRecord(t, func(*testing.T) webapitest.Seeder {
		return rowStore{&webapitest.MemoryStore{}, &sync.Mutex{}, &sync.Mutex{}}
	})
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
		{"records outside the transaction", wrap(eager), []string{
			"ReplacePasswordHash", "BeginTOTP", "EnableTOTP", "DisableTOTP", "ReplaceRecoveryCodes",
			"LinkIdentity", "UnlinkIdentity", "UseRecoveryCode", "CreateFederated",
		}, "inside_the_transaction"},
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
