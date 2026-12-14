package dist_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/dist"
	"github.com/aurimasniekis/go-x/claude/dist/disttest"
)

func vs(in ...string) []dist.Version {
	out := make([]dist.Version, len(in))
	for i, s := range in {
		out[i] = dist.Version(s)
	}
	return out
}

func TestAcquireExactVersionHolds(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.add("2.1.1")
	res, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: "2.1.1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "2.1.1" || res.Target != "2.1.1" || res.Pending() || res.Fallback != "" || res.Path != e.binary("2.1.1") || res.Requested != "2.1.1" {
		t.Fatalf("resolution = %+v", res)
	}
	if !slices.Equal(e.m.Held(), vs("2.1.1")) {
		t.Fatalf("held %v", e.m.Held())
	}
	release()
	release() // idempotent
	if len(e.m.Held()) != 0 {
		t.Fatalf("held after release: %v", e.m.Held())
	}
	if _, _, err := e.m.Acquire(ctxT(t), dist.Request{Target: "nope"}); !errors.Is(err, dist.ErrInvalidVersion) {
		t.Fatalf("invalid target: %v", err)
	}
	if _, _, err := e.m.Acquire(ctxT(t), dist.Request{Target: "9.9.9"}); !errors.Is(err, dist.ErrNotFound) {
		t.Fatalf("unpublished: %v", err)
	}
}

// A GC that runs right after Acquire decided keeps the held version; once released it may go.
func TestAcquireHoldBeatsGC(t *testing.T) {
	t.Parallel()
	e := newEnv(t, dist.WithKeep(1))
	e.install(t, "2.1.1", "2.1.2")
	var removed []dist.Version
	ran := false
	e.m.SetAfterHold(func(dist.Resolution) {
		var err error
		if removed, err = e.m.GC(ctxT(t), nil, nil); err != nil {
			t.Error(err)
		}
		ran = true
	})
	hits := e.srv.BinaryHits.Load()
	res, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: "2.1.1"})
	if err != nil {
		t.Fatal(err)
	}
	if !ran || len(removed) != 0 {
		t.Fatalf("GC after the hold removed %v (ran %v)", removed, ran)
	}
	if e.srv.BinaryHits.Load() != hits || !bytes.Equal(mustRead(t, res.Path), disttest.StubBinary("2.1.1")) {
		t.Fatal("a cached version was downloaded again or is gone")
	}
	e.m.SetAfterHold(nil)
	release()
	removed, err = e.m.GC(ctxT(t), nil, nil)
	if err != nil || !slices.Equal(removed, vs("2.1.1")) {
		t.Fatalf("GC after release = %v, %v", removed, err)
	}
}

func TestAcquireChannel(t *testing.T) {
	t.Parallel()
	t.Run("target cached", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.install(t, "2.1.1")
		e.srv.SetPointer("stable", "2.1.1")
		res, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: "stable"})
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if res.Version != "2.1.1" || res.Target != "2.1.1" || res.Requested != "stable" || res.Fallback != "" {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("empty target means latest and installs when nothing is cached", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.add("2.1.4")
		e.srv.SetPointer("latest", "2.1.4")
		res, release, err := e.m.Acquire(ctxT(t), dist.Request{})
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if res.Version != "2.1.4" || res.Requested != "latest" || res.Fallback != "" {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("new target downloads in the background while the previous one runs", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.install(t, "2.1.1")
		e.add("2.1.2")
		e.srv.SetPointer("latest", "2.1.1")
		if _, err := e.m.Resolve(ctxT(t), "latest"); err != nil {
			t.Fatal(err)
		}
		e.srv.SetPointer("latest", "2.1.2")
		e.clk.Advance(dist.DefaultRefresh)
		e.srv.Hold("2.1.2")

		res, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: "latest"})
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if res.Version != "2.1.1" || res.Target != "2.1.2" || !res.Pending() || res.Fallback != dist.FallbackPreviousTarget {
			t.Fatalf("%+v", res)
		}
		e.srv.Release()
		if _, err := e.m.Ensure(ctxT(t), "2.1.2"); err != nil { // joins the background install
			t.Fatal(err)
		}
		if got := versions(e.m); !slices.Equal(got, []string{"2.1.2", "2.1.1"}) {
			t.Fatalf("installed %v", got)
		}
	})
	t.Run("older cached version while the target downloads", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.install(t, "2.1.1", "2.1.9")
		e.add("2.1.5")
		e.srv.SetPointer("stable", "2.1.5")
		res, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: "stable"})
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		// 2.1.9 is newer than the target, so it never qualifies.
		if res.Version != "2.1.1" || res.Fallback != dist.FallbackOlderCached {
			t.Fatalf("%+v", res)
		}
		e.m.Close()
	})
	t.Run("pointer unavailable", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.install(t, "2.1.1", "2.1.3")
		res, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: "latest"}) // the fake has no pointer: 404
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if res.Version != "2.1.3" || res.Target != "" || res.Fallback != dist.FallbackNewestCached || !res.Pending() {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("pointer unavailable after a known target", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.install(t, "2.1.1", "2.1.3")
		e.srv.SetPointer("latest", "2.1.1")
		if _, err := e.m.Resolve(ctxT(t), "latest"); err != nil {
			t.Fatal(err)
		}
		e.srv.SetPointer("latest", "bogus")
		e.clk.Advance(dist.DefaultRefresh)
		res, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: "latest"})
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if res.Version != "2.1.1" || res.Fallback != dist.FallbackLastTarget || !dist.IsFallback(res.Fallback) {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("pointer unavailable and nothing cached", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		if _, _, err := e.m.Acquire(ctxT(t), dist.Request{Target: "latest"}); !errors.Is(err, dist.ErrNoVersion) {
			t.Fatalf("err = %v, want ErrNoVersion", err)
		}
	})
}

func TestIsFallback(t *testing.T) {
	t.Parallel()
	if dist.IsFallback("") || dist.IsFallback("other") || !dist.IsFallback(dist.FallbackOlderCached) {
		t.Fatal("IsFallback")
	}
}

func TestGC(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) *env {
		t.Helper()
		e := newEnv(t, dist.WithKeep(1))
		e.install(t, "2.1.1", "2.1.2", "2.1.3", "2.1.4", "2.1.5")
		return e
	}
	t.Run("keeps the newest and removes the rest", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		removed, err := e.m.GC(ctxT(t), nil, nil)
		if err != nil || !slices.Equal(removed, vs("2.1.4", "2.1.3", "2.1.2", "2.1.1")) {
			t.Fatalf("removed %v, %v", removed, err)
		}
		if got := versions(e.m); !slices.Equal(got, []string{"2.1.5"}) {
			t.Fatalf("installed %v", got)
		}
		entries, _ := os.ReadDir(e.dir)
		for _, en := range entries {
			if strings.Contains(en.Name(), ".gc-") {
				t.Fatalf("leftover %s", en.Name())
			}
		}
	})
	t.Run("never removes pinned, in use, held or channel targets", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.srv.SetPointer("stable", "2.1.3")
		if _, err := e.m.Resolve(ctxT(t), "stable"); err != nil {
			t.Fatal(err)
		}
		_, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: "2.1.2"}) // held
		if err != nil {
			t.Fatal(err)
		}
		inUse := func(context.Context) ([]dist.Version, error) { return vs("2.1.4"), nil }
		removed, err := e.m.GC(ctxT(t), vs("2.1.1"), inUse) // pinned 2.1.1, in use 2.1.4, target 2.1.3, held 2.1.2
		if err != nil || len(removed) != 0 {
			t.Fatalf("removed %v, %v", removed, err)
		}
		release()
		removed, err = e.m.GC(ctxT(t), vs("2.1.1"), inUse)
		if err != nil || !slices.Equal(removed, vs("2.1.2")) {
			t.Fatalf("after release removed %v, %v", removed, err)
		}
	})
	t.Run("previous channel target is protected", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.srv.SetPointer("latest", "2.1.2")
		if _, err := e.m.Resolve(ctxT(t), "latest"); err != nil {
			t.Fatal(err)
		}
		e.srv.SetPointer("latest", "2.1.5")
		e.clk.Advance(dist.DefaultRefresh)
		if _, err := e.m.Resolve(ctxT(t), "latest"); err != nil {
			t.Fatal(err)
		}
		removed, err := e.m.GC(ctxT(t), nil, nil)
		if err != nil || !slices.Equal(removed, vs("2.1.4", "2.1.3", "2.1.1")) {
			t.Fatalf("removed %v, %v", removed, err)
		}
	})
	t.Run("inUse error aborts without removing", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		boom := errors.New("journal offline")
		removed, err := e.m.GC(ctxT(t), nil, func(context.Context) ([]dist.Version, error) { return nil, boom })
		if !errors.Is(err, boom) || len(removed) != 0 || len(e.m.Installed()) != 5 {
			t.Fatalf("removed %v, err %v", removed, err)
		}
	})
	t.Run("canceled context stops the pass", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		ctx, cancel := context.WithCancel(ctxT(t))
		cancel()
		if _, err := e.m.GC(ctx, nil, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestTamperPolicy(t *testing.T) {
	t.Parallel()
	acquire := func(t *testing.T, e *env, v string) dist.Resolution {
		t.Helper()
		res, release, err := e.m.Acquire(ctxT(t), dist.Request{Target: v})
		if err != nil {
			t.Fatal(err)
		}
		release()
		return res
	}
	t.Run("unchanged binary is not hashed again", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.install(t, "2.1.1")
		before := e.m.Hashes()
		acquire(t, e, "2.1.1")
		acquire(t, e, "2.1.1")
		if e.m.Hashes() != before {
			t.Fatalf("hashed %d times for an unchanged binary", e.m.Hashes()-before)
		}
	})
	t.Run("stat change with the same content re-hashes and keeps the version", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.install(t, "2.1.1")
		hits, before := e.srv.BinaryHits.Load(), e.m.Hashes()
		if err := os.Chmod(e.binary("2.1.1"), 0o755); err != nil { //nolint:gosec // ctime changes, content does not
			t.Fatal(err)
		}
		acquire(t, e, "2.1.1")
		if e.m.Hashes() != before+1 || e.srv.BinaryHits.Load() != hits {
			t.Fatalf("hashes %d -> %d, downloads %d -> %d", before, e.m.Hashes(), hits, e.srv.BinaryHits.Load())
		}
		acquire(t, e, "2.1.1") // fingerprint recorded again
		if e.m.Hashes() != before+1 {
			t.Fatal("hashed again without a change")
		}
	})
	t.Run("changed content is found, removed and installed again", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.install(t, "2.1.1")
		hits := e.srv.BinaryHits.Load()
		path := e.binary("2.1.1")
		if err := os.Chmod(path, 0o755); err != nil { //nolint:gosec // to be able to overwrite
			t.Fatal(err)
		}
		evil := bytes.ToUpper(disttest.StubBinary("2.1.1"))
		if err := os.WriteFile(path, evil, 0o755); err != nil { //nolint:gosec // the tamper
			t.Fatal(err)
		}
		res := acquire(t, e, "2.1.1")
		if e.srv.BinaryHits.Load() != hits+1 || !bytes.Equal(mustRead(t, res.Path), disttest.StubBinary("2.1.1")) {
			t.Fatal("the tampered binary was not replaced by a fresh download")
		}
	})
	t.Run("a replaced binary of another size fails the cheap check", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.install(t, "2.1.1")
		hits := e.srv.BinaryHits.Load()
		dir := filepath.Join(e.dir, "2.1.1")
		if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a directory needs x
			t.Fatal(err)
		}
		if err := os.Remove(e.binary("2.1.1")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(e.binary("2.1.1"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil { //nolint:gosec // the tamper
			t.Fatal(err)
		}
		acquire(t, e, "2.1.1")
		if e.srv.BinaryHits.Load() != hits+1 {
			t.Fatal("not reinstalled")
		}
	})
}

func TestVerify(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.install(t, "2.1.1", "2.1.2", "2.1.3")

	// 2.1.2: content changed. 2.1.3: manifest changed. Others: fine, not cached or invalid.
	if err := os.Chmod(e.binary("2.1.2"), 0o755); err != nil { //nolint:gosec // to tamper
		t.Fatal(err)
	}
	if err := os.WriteFile(e.binary("2.1.2"), bytes.ToUpper(disttest.StubBinary("2.1.2")), 0o755); err != nil { //nolint:gosec // the tamper
		t.Fatal(err)
	}
	d3 := filepath.Join(e.dir, "2.1.3")
	if err := os.Chmod(d3, 0o700); err != nil { //nolint:gosec // a directory needs x
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(d3, "manifest.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d3, "manifest.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	problems := e.m.Verify(ctxT(t), "2.1.1", "2.1.2", "2.1.3", "9.9.9", "bad")
	if len(problems) != 2 || !errors.Is(problems["2.1.2"], dist.ErrVerify) || !errors.Is(problems["2.1.3"], dist.ErrVerify) {
		t.Fatalf("problems = %v", problems)
	}
	if got := versions(e.m); !slices.Equal(got, []string{"2.1.1"}) {
		t.Fatalf("installed after verify %v", got)
	}
}

func TestVerifyCancelledKeepsVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.install(t, "2.1.1")
	ctx, cancel := context.WithCancel(ctxT(t))
	cancel()
	problems := e.m.Verify(ctx, "2.1.1")
	if problems["2.1.1"] == nil || errors.Is(problems["2.1.1"], dist.ErrVerify) {
		t.Fatalf("problems = %v", problems)
	}
	if got := versions(e.m); !slices.Equal(got, []string{"2.1.1"}) {
		t.Fatalf("a canceled check removed the version: %v", got)
	}
}

func TestLinkedVersionDirectoryIsNotInstalled(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.install(t, "2.1.1")
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(e.dir, "2.1.2")); err != nil {
		t.Fatal(err)
	}
	if got := versions(e.m); !slices.Equal(got, []string{"2.1.1"}) {
		t.Fatalf("installed %v", got)
	}
	// Installing over the link removes it first.
	e.add("2.1.2")
	if _, err := e.m.Ensure(ctxT(t), "2.1.2"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(e.dir, "2.1.2")); err != nil || !fi.IsDir() {
		t.Fatalf("2.1.2: %v %v", fi, err)
	}
}

func TestClean(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.install(t, "2.1.1")
	for _, name := range []string{"2.1.2.tmp-abc", "2.1.3.gc-def"} {
		if err := os.MkdirAll(filepath.Join(e.dir, name, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	keep := filepath.Join(e.dir, "other-dir")
	if err := os.Mkdir(keep, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Clean(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(e.dir)
	var names []string
	for _, en := range entries {
		if !strings.HasPrefix(en.Name(), ".") {
			names = append(names, en.Name())
		}
	}
	if !slices.Equal(names, []string{"2.1.1", "other-dir"}) {
		t.Fatalf("entries %v", names)
	}
}

func TestEnsureKeepsHeldVersionOnTransientCheckError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.install(t, "2.1.1")
	_, release, err := e.m.Acquire(t.Context(), dist.Request{Target: "2.1.1"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	before, err := os.Stat(e.binary("2.1.1"))
	if err != nil {
		t.Fatal(err)
	}

	verified := filepath.Join(e.dir, "2.1.1", "verified.json")
	if err := os.Chmod(verified, 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(verified, 0o400) }()
	if _, err := os.ReadFile(verified); err == nil {
		t.Skip("file permissions are not enforced (running as root?)")
	}

	other := e.srv.Manager(t, e.dir, dist.WithClock(e.clk))
	if _, err := other.Ensure(t.Context(), "2.1.1"); err == nil {
		t.Fatal("Ensure replaced or accepted a version it could not check")
	}
	after, err := os.Stat(e.binary("2.1.1"))
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("the held binary was replaced: %v", err)
	}
}

func TestEnsureKeepsHeldDamagedVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.install(t, "2.1.1")
	_, release, err := e.m.Acquire(t.Context(), dist.Request{Target: "2.1.1"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	dir := filepath.Join(e.dir, "2.1.1")
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a directory needs x
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, dist.BinaryName)); err != nil {
		t.Fatal(err)
	}

	other := e.srv.Manager(t, e.dir, dist.WithClock(e.clk))
	if _, err := other.Ensure(t.Context(), "2.1.1"); err == nil {
		t.Fatal("Ensure removed a version another launch holds")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the held version directory is gone: %v", err)
	}
}
