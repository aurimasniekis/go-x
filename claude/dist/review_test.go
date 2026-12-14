package dist_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/dist"
	"github.com/aurimasniekis/go-x/claude/dist/disttest"
)

// A GC from a second manager on the same directory (as a second process would run) keeps a version the first one holds.
func TestGCOfAnotherManagerKeepsHeldVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t, dist.WithKeep(1))
	e.install(t, "2.1.1")
	other := e.srv.Manager(t, e.dir, dist.WithClock(e.clk), dist.WithKeep(1))
	e.add("2.1.2")
	if _, err := other.Ensure(ctxT(t), "2.1.2"); err != nil {
		t.Fatal(err)
	}

	res, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: "2.1.1"})
	if err != nil {
		t.Fatal(err)
	}
	removed, err := other.GC(ctxT(t), nil, nil)
	if err != nil || len(removed) != 0 {
		t.Fatalf("GC removed %v (err %v) while another manager held 2.1.1", removed, err)
	}
	if !bytes.Equal(mustRead(t, res.Path), disttest.StubBinary("2.1.1")) {
		t.Fatal("the held binary is gone")
	}

	// Two holds share the lock; it ends with the last release.
	_, release2, err := e.m.Acquire(ctxT(t), dist.Request{Target: "2.1.1"})
	if err != nil {
		t.Fatal(err)
	}
	release()
	if removed, _ := other.GC(ctxT(t), nil, nil); len(removed) != 0 {
		t.Fatalf("GC removed %v while a hold was left", removed)
	}
	release2()
	removed, err = other.GC(ctxT(t), nil, nil)
	if err != nil || !slices.Equal(removed, vs("2.1.1")) {
		t.Fatalf("GC after the release removed %v (err %v)", removed, err)
	}
}

// A hold on a version another process is removing is not taken; Acquire decides again and installs it.
func TestAcquireAfterRemovalByAnotherManager(t *testing.T) {
	t.Parallel()
	e := newEnv(t, dist.WithKeep(1))
	e.install(t, "2.1.1", "2.1.2")
	other := e.srv.Manager(t, e.dir, dist.WithClock(e.clk), dist.WithKeep(1))
	if removed, err := other.GC(ctxT(t), nil, nil); err != nil || !slices.Equal(removed, vs("2.1.1")) {
		t.Fatalf("GC removed %v (err %v)", removed, err)
	}
	res, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: "2.1.1"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if res.Version != "2.1.1" || !bytes.Equal(mustRead(t, res.Path), disttest.StubBinary("2.1.1")) {
		t.Fatalf("resolution = %+v", res)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Persisting the channel pointers works without a warning, and a new manager reads them back.
func TestChannelPointersPersist(t *testing.T) {
	t.Parallel()
	var logs syncBuffer
	e := newEnv(t, dist.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	e.add("2.1.1", "2.1.2")
	e.srv.SetPointer(dist.ChannelLatest, "2.1.1")
	if v, err := e.m.Resolve(ctxT(t), dist.ChannelLatest); err != nil || v != "2.1.1" {
		t.Fatalf("Resolve = %v, %v", v, err)
	}
	if strings.Contains(logs.String(), "persist") {
		t.Fatalf("unexpected warning:\n%s", logs.String())
	}
	if _, err := os.Stat(filepath.Join(e.dir, "channels.json")); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(e.dir, ".channels.json.tmp-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}

	e.srv.SetPointer(dist.ChannelLatest, "2.1.2")
	again := e.srv.Manager(t, e.dir, dist.WithClock(e.clk))
	if v, err := again.Resolve(ctxT(t), dist.ChannelLatest); err != nil || v != "2.1.1" {
		t.Fatalf("a new manager resolved %v, %v; want the persisted 2.1.1 (still fresh)", v, err)
	}
}

// A channel target that keeps failing to install is downloaded once, not on every launch, until the backoff passes.
func TestFailingTargetIsNotDownloadedOnEveryLaunch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.install(t, "2.1.1")
	e.add("2.1.2")
	e.srv.SetBinary("2.1.2", []byte("tampered"))
	e.srv.SetPointer(dist.ChannelLatest, "2.1.2")

	acquire := func() {
		t.Helper()
		res, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: dist.ChannelLatest})
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if res.Version != "2.1.1" || res.Fallback == "" {
			t.Fatalf("resolution = %+v", res)
		}
		e.m.Wait()
	}
	hits := e.srv.BinaryHits.Load()
	for range 5 {
		acquire()
	}
	if got := e.srv.BinaryHits.Load() - hits; got != 1 {
		t.Fatalf("%d downloads of the failing target in 5 launches, want 1", got)
	}

	e.clk.Advance(dist.DefaultRefresh) // the window of the first failure is over
	acquire()
	if got := e.srv.BinaryHits.Load() - hits; got != 2 {
		t.Fatalf("%d downloads after the backoff, want 2", got)
	}
	acquire() // the second failure doubles the window
	if got := e.srv.BinaryHits.Load() - hits; got != 2 {
		t.Fatalf("%d downloads inside the doubled window, want 2", got)
	}

	// Once the host serves a good build, the next try after the window installs it.
	e.srv.Add("2.1.2", disttest.StubBinary("2.1.2"))
	e.clk.Advance(2 * dist.DefaultRefresh)
	_, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: dist.ChannelLatest})
	if err != nil {
		t.Fatal(err)
	}
	release()
	e.m.Wait()
	if got := versions(e.m); !slices.Equal(got, []string{"2.1.2", "2.1.1"}) {
		t.Fatalf("installed = %v, want the fixed target installed in the background", got)
	}
}

// A platform the manifest lacks fails the same way and is not retried on every launch either.
func TestMissingPlatformIsNotRetriedOnEveryLaunch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.install(t, "2.1.1")
	e.add("2.1.2")
	e.srv.SetManifest("2.1.2", []byte(`{"version":"2.1.2","platforms":{}}`))
	e.srv.SetPointer(dist.ChannelLatest, "2.1.2")
	for range 3 {
		_, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: dist.ChannelLatest})
		if err != nil {
			t.Fatal(err)
		}
		release()
		e.m.Wait()
	}
	if _, err := e.m.Ensure(ctxT(t), "2.1.2"); !errors.Is(err, dist.ErrNotFound) {
		t.Fatalf("Ensure = %v, want ErrNotFound (explicit calls always try)", err)
	}
}

// Verify keeps a version it could not read (an I/O error proves nothing) and removes one that is damaged.
func TestVerifyKeepsVersionOnIOError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.install(t, "2.1.1")
	dir := filepath.Join(e.dir, "2.1.1")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // G302: a test directory, made writable to delete it
	if f, err := os.Open(dir); err == nil {        // running as root: permissions do not apply
		_ = f.Close()
		t.Skip("directory permissions are not enforced")
	}
	problems := e.m.Verify(ctxT(t), "2.1.1")
	err := problems["2.1.1"]
	if err == nil || errors.Is(err, dist.ErrVerify) {
		t.Fatalf("Verify = %v, want a non-ErrVerify error", err)
	}
	if _, serr := os.Lstat(dir); serr != nil {
		t.Fatalf("the version was removed: %v", serr)
	}
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // G302: a directory needs x to be read
		t.Fatal(err)
	}
	if got := versions(e.m); !slices.Equal(got, []string{"2.1.1"}) {
		t.Fatalf("installed = %v", got)
	}
}

// Concurrent channel resolutions on a cold cache all get the same answer.
func TestConcurrentResolveShareThePointerFetch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.add("2.1.1")
	e.srv.SetPointer(dist.ChannelLatest, "2.1.1")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctxT(t), time.Minute)
			defer cancel()
			if v, err := e.m.Resolve(ctx, dist.ChannelLatest); err != nil || v != "2.1.1" {
				t.Errorf("Resolve = %v, %v", v, err)
			}
		})
	}
	wg.Wait()
}
