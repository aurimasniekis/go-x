package webapitest_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

func TestMemoryStoreChangeCheck(t *testing.T) {
	t.Parallel()
	webapitest.RunChangeCheck(t, func(*testing.T) webapitest.Seeder { return &webapitest.MemoryStore{} })
}

// A store without identity linking is checked for the other writes only.
func TestChangeCheckWithoutIdentities(t *testing.T) {
	t.Parallel()
	webapitest.RunChangeCheck(t, func(*testing.T) webapitest.Seeder {
		return struct{ webapitest.Seeder }{&webapitest.MemoryStore{}}
	})
}

var errLocked = errors.New("the account is locked")

// failFast is a store whose locked-out writer fails at once instead of
// waiting. It has no identity linking.
type failFast struct {
	webapitest.Seeder
	mu *sync.Mutex
}

func (s failFast) locked(write func() error) error {
	if !s.mu.TryLock() {
		return errLocked
	}
	defer s.mu.Unlock()
	return write()
}

func (s failFast) ReplacePasswordHash(ctx context.Context, id, old, fresh string) (won bool, err error) {
	err = s.locked(func() error {
		won, err = s.Seeder.ReplacePasswordHash(ctx, id, old, fresh)
		return err
	})
	return won, err
}

func (s failFast) BeginTOTP(ctx context.Context, id string, secret []byte) error {
	return s.locked(func() error { return s.Seeder.BeginTOTP(ctx, id, secret) })
}

func (s failFast) EnableTOTP(ctx context.Context, id string, secret []byte, step int64, codes [][]byte) (won bool, err error) {
	err = s.locked(func() error {
		won, err = s.Seeder.EnableTOTP(ctx, id, secret, step, codes)
		return err
	})
	return won, err
}

func (s failFast) DisableTOTP(ctx context.Context, id string) error {
	return s.locked(func() error { return s.Seeder.DisableTOTP(ctx, id) })
}

func (s failFast) ReplaceRecoveryCodes(ctx context.Context, id string, codes [][]byte) error {
	return s.locked(func() error { return s.Seeder.ReplaceRecoveryCodes(ctx, id, codes) })
}

// A writer that is locked out may fail instead of waiting.
func TestChangeCheckWithAWriterThatFailsAtOnce(t *testing.T) {
	t.Parallel()
	webapitest.RunChangeCheck(t, func(*testing.T) webapitest.Seeder {
		return failFast{Seeder: &webapitest.MemoryStore{}, mu: &sync.Mutex{}}
	})
}

// ignoring is a store that drops the check of every write.
type ignoring struct{ *webapitest.MemoryStore }

func drop(ctx context.Context) context.Context { return webapi.ContextWithChangeCheck(ctx, nil) }

func (s ignoring) ReplacePasswordHash(ctx context.Context, id, old, fresh string) (bool, error) {
	return s.MemoryStore.ReplacePasswordHash(drop(ctx), id, old, fresh)
}

func (s ignoring) BeginTOTP(ctx context.Context, id string, secret []byte) error {
	return s.MemoryStore.BeginTOTP(drop(ctx), id, secret)
}

func (s ignoring) EnableTOTP(ctx context.Context, id string, secret []byte, step int64, codes [][]byte) (bool, error) {
	return s.MemoryStore.EnableTOTP(drop(ctx), id, secret, step, codes)
}

func (s ignoring) DisableTOTP(ctx context.Context, id string) error {
	return s.MemoryStore.DisableTOTP(drop(ctx), id)
}

func (s ignoring) ReplaceRecoveryCodes(ctx context.Context, id string, codes [][]byte) error {
	return s.MemoryStore.ReplaceRecoveryCodes(drop(ctx), id, codes)
}

func (s ignoring) LinkIdentity(ctx context.Context, id, iss, sub string) error {
	return s.MemoryStore.LinkIdentity(drop(ctx), id, iss, sub)
}

func (s ignoring) UnlinkIdentity(ctx context.Context, id, iss, sub string) error {
	return s.MemoryStore.UnlinkIdentity(drop(ctx), id, iss, sub)
}

// The suite must fail such a store. A failing subtest fails its parent, so it
// runs in a test process of its own.
func TestChangeCheckFailsAStoreThatIgnoresIt(t *testing.T) {
	t.Parallel()
	const env = "WEBAPITEST_IGNORING_STORE"
	if os.Getenv(env) != "" {
		webapitest.RunChangeCheck(t, func(*testing.T) webapitest.Seeder { return ignoring{&webapitest.MemoryStore{}} })
		return
	}
	//nolint:gosec // this test binary, with fixed arguments
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestChangeCheckFailsAStoreThatIgnoresIt$", "-test.v")
	cmd.Env = append(os.Environ(), env+"=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the suite passed:\n%s", out)
	}
	for _, write := range []string{
		"ReplacePasswordHash", "BeginTOTP", "EnableTOTP", "DisableTOTP",
		"ReplaceRecoveryCodes", "LinkIdentity", "UnlinkIdentity",
	} {
		for _, sub := range []string{"refused", "inside_the_transaction"} {
			want := "--- FAIL: TestChangeCheckFailsAStoreThatIgnoresIt/" + write + "/" + sub
			if !strings.Contains(string(out), want) {
				t.Errorf("no %q in the output", want)
			}
		}
	}
}

// outside is a store that calls the check of DisableTOTP before the write, not
// in it.
type outside struct{ *webapitest.MemoryStore }

func (s outside) DisableTOTP(ctx context.Context, id string) error {
	if check, ok := webapi.ChangeCheckFrom(ctx); ok {
		u, _ := s.User(id)
		if err := check(ctx, nil, u); err != nil {
			return fmt.Errorf("check: %w", err)
		}
	}
	return s.MemoryStore.DisableTOTP(drop(ctx), id)
}

// The suite must fail such a store, in a test process of its own as above.
func TestChangeCheckFailsAStoreThatChecksOutsideTheWrite(t *testing.T) {
	t.Parallel()
	const env = "WEBAPITEST_OUTSIDE_STORE"
	if os.Getenv(env) != "" {
		webapitest.RunChangeCheck(t, func(*testing.T) webapitest.Seeder { return outside{&webapitest.MemoryStore{}} })
		return
	}
	//nolint:gosec // this test binary, with fixed arguments
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestChangeCheckFailsAStoreThatChecksOutsideTheWrite$", "-test.v")
	cmd.Env = append(os.Environ(), env+"=1")
	out, err := cmd.CombinedOutput()
	const want = "--- FAIL: TestChangeCheckFailsAStoreThatChecksOutsideTheWrite/DisableTOTP/inside_the_transaction"
	if err == nil || !strings.Contains(string(out), want) {
		t.Errorf("no %q in the output:\n%s", want, out)
	}
}
