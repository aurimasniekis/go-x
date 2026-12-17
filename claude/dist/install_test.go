package dist_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/claude/dist"
	"github.com/aurimasniekis/go-x/claude/dist/disttest"
	"github.com/aurimasniekis/go-x/clock"
)

func TestEnsureInstallsReadOnly(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := disttest.StubBinary("2.1.5")
	e.srv.Add("2.1.5", body)

	inst, err := e.m.Ensure(ctxT(t), "2.1.5")
	if err != nil {
		t.Fatal(err)
	}
	if inst.Version != "2.1.5" || inst.Platform != disttest.Platform || inst.Size != int64(len(body)) || inst.Path != e.binary("2.1.5") {
		t.Fatalf("installed = %+v", inst)
	}
	if !inst.FetchedAt.Equal(epoch) {
		t.Fatalf("FetchedAt = %v, want the fake clock's %v", inst.FetchedAt, epoch)
	}
	if !bytes.Equal(mustRead(t, inst.Path), body) {
		t.Fatal("binary content differs")
	}
	for path, want := range map[string]os.FileMode{
		filepath.Join(e.dir, "2.1.5"): 0o500,
		inst.Path:                     0o555,
		filepath.Join(e.dir, "2.1.5", "manifest.json"): 0o400,
		filepath.Join(e.dir, "2.1.5", "verified.json"): 0o400,
	} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s mode %v, want %v", path, fi.Mode().Perm(), want)
		}
	}
	var v dist.Installed
	if err := json.Unmarshal(mustRead(t, filepath.Join(e.dir, "2.1.5", "verified.json")), &v); err != nil || v.SHA256 != inst.SHA256 {
		t.Fatalf("verified.json: %+v %v", v, err)
	}

	hits := e.srv.BinaryHits.Load()
	again, err := e.m.Ensure(ctxT(t), "2.1.5")
	if err != nil || again.Path != inst.Path || e.srv.BinaryHits.Load() != hits {
		t.Fatalf("second Ensure = %+v, %v (downloads %d -> %d)", again, err, hits, e.srv.BinaryHits.Load())
	}
	if got := versions(e.m); len(got) != 1 || got[0] != "2.1.5" {
		t.Fatalf("Installed = %v", got)
	}
}

func TestEnsureErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, v := range []dist.Version{"", "latest", "2.1", "../2.1.1"} {
		if _, err := e.m.Ensure(ctxT(t), v); !errors.Is(err, dist.ErrInvalidVersion) {
			t.Errorf("Ensure(%q) = %v, want ErrInvalidVersion", v, err)
		}
	}
	if _, err := e.m.Ensure(ctxT(t), "9.9.9"); !errors.Is(err, dist.ErrNotFound) {
		t.Errorf("unpublished version: %v, want ErrNotFound", err)
	}
	ctx, cancel := context.WithCancel(ctxT(t))
	cancel()
	e.add("2.1.1")
	if _, err := e.m.Ensure(ctx, "2.1.1"); err == nil {
		t.Error("canceled context: want an error")
	}
	e.m.Prefetch("bad") // ignored
}

// Tampered downloads are refused and leave nothing behind.
func TestEnsureRefusesTampering(t *testing.T) {
	t.Parallel()
	good := disttest.StubBinary("2.1.7")
	manifest := func(mod func(m map[string]any, p map[string]any)) func(*disttest.Server) {
		return func(s *disttest.Server) {
			var m map[string]any
			if err := json.Unmarshal(s.Manifest("2.1.7"), &m); err != nil {
				panic(err)
			}
			plat, _ := m["platforms"].(map[string]any)
			p, _ := plat[disttest.Platform].(map[string]any)
			mod(m, p)
			raw, _ := json.Marshal(m)
			s.SetManifest("2.1.7", raw)
		}
	}
	tests := []struct {
		name   string
		tamper func(*disttest.Server)
	}{
		{"binary bytes changed, same size", func(s *disttest.Server) { s.SetBinary("2.1.7", bytes.ToUpper(good)) }},
		{"binary shorter than the manifest", func(s *disttest.Server) { s.SetBinary("2.1.7", good[:len(good)-1]) }},
		{"binary longer than the manifest", func(s *disttest.Server) { s.SetBinary("2.1.7", append(append([]byte{}, good...), 'x')) }},
		{"manifest is not JSON", func(s *disttest.Server) { s.SetManifest("2.1.7", []byte("<html>")) }},
		{"manifest for another version", manifest(func(m, _ map[string]any) { m["version"] = "2.1.8" })},
		{"manifest checksum changed", manifest(func(_, p map[string]any) { p["checksum"] = strings.Repeat("0", 64) })},
		{"manifest checksum malformed", manifest(func(_, p map[string]any) { p["checksum"] = "ABC" })},
		{"manifest names another binary", manifest(func(_, p map[string]any) { p["binary"] = "evil" })},
		{"manifest size zero", manifest(func(_, p map[string]any) { p["size"] = 0 })},
		{"manifest size absurd", manifest(func(_, p map[string]any) { p["size"] = int64(1) << 40 })},
		{"manifest size smaller than the binary", manifest(func(_, p map[string]any) { p["size"] = 3 })},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.srv.Add("2.1.7", good)
			tc.tamper(e.srv)
			_, err := e.m.Ensure(ctxT(t), "2.1.7")
			if !errors.Is(err, dist.ErrVerify) {
				t.Fatalf("err = %v, want ErrVerify", err)
			}
			if got := versions(e.m); len(got) != 0 {
				t.Fatalf("installed %v after a refused download", got)
			}
			entries, _ := os.ReadDir(e.dir)
			for _, en := range entries {
				if strings.HasPrefix(en.Name(), "2.1.7") {
					t.Fatalf("leftover %s", en.Name())
				}
			}
		})
	}
}

func TestEnsureNoPlatformBuild(t *testing.T) {
	t.Parallel()
	e := newEnv(t, dist.WithPlatform("darwin-arm64"))
	e.add("2.1.1") // the fake serves linux-x64 only
	if _, err := e.m.Ensure(ctxT(t), "2.1.1"); !errors.Is(err, dist.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestConcurrentEnsureInstallsOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t, dist.WithClock(clock.System())) // both managers poll the shared lock on the real clock
	e.add("2.1.9")
	e.srv.Hold("2.1.9")

	// Eight callers on one manager, and a second manager on the same directory (another process): one download.
	other := e.srv.Manager(t, e.dir)
	var wg sync.WaitGroup
	errs := make(chan error, 9)
	for i := range 9 {
		m := e.m
		if i == 8 {
			m = other
		}
		wg.Go(func() {
			_, err := m.Ensure(ctxT(t), "2.1.9")
			errs <- err
		})
	}
	e.srv.Release()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if hits := e.srv.BinaryHits.Load(); hits != 1 {
		t.Fatalf("binary downloaded %d times, want 1", hits)
	}
}

func TestWaitHook(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var started, ended []string
	hook := func(_ context.Context, what string) func() {
		mu.Lock()
		defer mu.Unlock()
		started = append(started, what)
		if what == dist.WaitChannel {
			return nil // a nil done is allowed
		}
		return func() { mu.Lock(); ended = append(ended, what); mu.Unlock() }
	}
	e := newEnv(t, dist.WithWaitHook(hook))
	e.add("2.1.1")
	e.srv.SetPointer("latest", "2.1.1")
	if _, err := e.m.Resolve(ctxT(t), "latest"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Ensure(ctxT(t), "2.1.1"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(started) != 2 || started[0] != dist.WaitChannel || started[1] != dist.WaitDownload || len(ended) != 1 || ended[0] != dist.WaitDownload {
		t.Fatalf("started %v ended %v", started, ended)
	}
}

func TestNewChecksCacheDir(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(t *testing.T, dir string) string
	}{
		{"symbolic link", func(t *testing.T, dir string) string {
			t.Helper()
			target := filepath.Join(dir, "target")
			link := filepath.Join(dir, "link")
			if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
		{"regular file", func(t *testing.T, dir string) string {
			t.Helper()
			p := filepath.Join(dir, "file")
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}},
		{"group writable", func(t *testing.T, dir string) string {
			t.Helper()
			p := filepath.Join(dir, "shared")
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p, 0o770); err != nil { //nolint:gosec // the point of the test
				t.Fatal(err)
			}
			return p
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := dist.New(tc.setup(t, t.TempDir()), dist.WithPlatform(disttest.Platform))
			if err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestCloseIsIdempotentAndStopsInstalls(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.install(t, "2.1.1")
	e.add("2.1.2")
	e.srv.Hold("2.1.2")

	res := make(chan error, 1)
	go func() {
		_, err := e.m.Ensure(context.Background(), "2.1.2")
		res <- err
	}()
	for e.srv.BinaryHits.Load() == 0 { // the install is in flight
		runtime.Gosched()
	}
	e.m.Close()
	e.m.Close()
	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatalf("in-flight Ensure = %v, want context.Canceled", err)
	}
	if _, err := e.m.Ensure(ctxT(t), "2.1.2"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Ensure after Close = %v, want context.Canceled", err)
	}
	if _, err := e.m.Ensure(ctxT(t), "2.1.1"); err != nil {
		t.Fatalf("cached version after Close: %v", err)
	}
}

// TestInstallAndRemoveWhereReadOnlyDirRenameIsRefused covers macOS, where renaming a directory its owner cannot write
// fails: install must rename before making the directory read-only, and removal must make it writable before renaming.
func TestInstallAndRemoveWhereReadOnlyDirRenameIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t, dist.WithKeep(1))
	e.m.RefuseReadOnlyDirRename()
	e.install(t, "2.1.1", "2.1.2")
	fi, err := os.Stat(filepath.Join(e.dir, "2.1.2"))
	if err != nil || fi.Mode().Perm() != 0o500 {
		t.Fatalf("installed directory = %v, %v; want mode 0500", fi, err)
	}
	removed, err := e.m.GC(ctxT(t), nil, nil)
	if err != nil {
		t.Fatalf("GC: %v", err)
	}
	if len(removed) != 1 || removed[0] != "2.1.1" {
		t.Fatalf("GC removed %v, want [2.1.1]", removed)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "2.1.1")); !os.IsNotExist(err) {
		t.Fatalf("2.1.1 still there: %v", err)
	}
}

func TestEnsureFailedRenameLeavesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.m.SetRenameDir(func(string, string) error { return os.ErrPermission })
	e.add("2.1.1")
	if _, err := e.m.Ensure(ctxT(t), "2.1.1"); err == nil {
		t.Fatal("Ensure succeeded though the rename failed")
	}
	if _, err := os.Stat(filepath.Join(e.dir, "2.1.1")); !os.IsNotExist(err) {
		t.Fatalf("version directory exists: %v", err)
	}
}

func TestEnsureFailedChmodRemovesVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.m.SetRenameDir(func(oldpath, newpath string) error {
		if err := os.Rename(oldpath, newpath); err != nil {
			return err
		}
		return os.RemoveAll(newpath) // the chmod after the rename now fails
	})
	e.add("2.1.1")
	if _, err := e.m.Ensure(ctxT(t), "2.1.1"); err == nil {
		t.Fatal("Ensure succeeded though the chmod failed")
	}
	if _, err := os.Stat(filepath.Join(e.dir, "2.1.1")); !os.IsNotExist(err) {
		t.Fatalf("version directory exists: %v", err)
	}
}
