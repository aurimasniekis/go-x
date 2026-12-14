package memory_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// TestDirDeleteDoesNotRemoveAnotherTombstone replays the interleaving that
// made the touch-delete-race conformance case flaky: Delete A decides to
// remove an old object and pauses; a Touch saves the object; Delete B moves
// it to the shared tombstone name and pauses; A resumes. A must not remove
// B's tombstone, or the object a successful Touch saved is lost.
func sum32(b []byte) [32]byte { return sha256.Sum256(b) }

func TestDirDeleteDoesNotRemoveAnotherTombstone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir() + "/store"
	open := func() *memory.Dir {
		d, err := memory.NewDir(root)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	da, db, dt := open(), open(), open()
	sc := memory.MustParseScope("demo/race")
	data := []byte("object")
	s := sum32(data)
	cutoff := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := dt.Put(ctx, sc, s, data); err != nil {
		t.Fatal(err)
	}

	aChecked, aRelease, aDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	memory.SetDirHook(da, func(stage string) {
		if stage == "checked" {
			close(aChecked)
			<-aRelease
		}
	})
	go func() {
		_, err := da.Delete(ctx, sc, s, cutoff)
		aDone <- err
	}()
	<-aChecked

	// The store's protocol: touch, and put again when the object is gone.
	for {
		err := dt.Touch(ctx, sc, s, cutoff)
		if err == nil {
			break
		}
		if !errors.Is(err, memory.ErrNotFound) {
			t.Fatal(err)
		}
		if err := dt.Put(ctx, sc, s, data); err != nil {
			t.Fatal(err)
		}
	}

	bTomb, bRelease, bDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	memory.SetDirHook(db, func(stage string) {
		if stage == "tombstoned" {
			close(bTomb)
			<-bRelease
		}
	})
	go func() {
		_, err := db.Delete(ctx, sc, s, cutoff)
		bDone <- err
	}()
	<-bTomb

	close(aRelease)
	if err := <-aDone; err != nil {
		t.Fatal(err)
	}
	close(bRelease)
	if err := <-bDone; err != nil {
		t.Fatal(err)
	}
	if got, err := dt.Get(ctx, sc, s); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("object after a successful Touch = %q, %v", got, err)
	}
}

// TestDirPutDoesNotReplaceTouchedObject: a Put that found the object missing
// and then lost the race to a Put and a Touch must not replace the touched
// file with one that has a fresh time (which a Delete could then remove
// although the Touch had succeeded).
func TestDirPutDoesNotReplaceTouchedObject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir() + "/store"
	open := func() *memory.Dir {
		d, err := memory.NewDir(root)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	slow, other := open(), open()
	sc := memory.MustParseScope("demo/race")
	data := []byte("object")
	s := sum32(data)
	cutoff := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

	paused, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	memory.SetDirHook(slow, func(stage string) {
		if stage == "put-checked" {
			close(paused)
			<-release
		}
	})
	go func() { done <- slow.Put(ctx, sc, s, data) }()
	<-paused
	if err := other.Put(ctx, sc, s, data); err != nil {
		t.Fatal(err)
	}
	if err := other.Touch(ctx, sc, s, cutoff); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if deleted, err := other.Delete(ctx, sc, s, cutoff); err != nil || deleted {
		t.Fatalf("Delete of a touched object = %v, %v; want false", deleted, err)
	}
	if got, err := other.Get(ctx, sc, s); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("object = %q, %v", got, err)
	}
}

// TestDirTouchSeesDeleteThatMovedTheFile: Chtimes may set the time on a file
// a Delete has already moved aside and examined (path resolution and the
// change are separate steps). The Delete then removes the file, so the Touch
// must not report success.
func TestDirTouchSeesDeleteThatMovedTheFile(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir() + "/store"
	toucher, err := memory.NewDir(root)
	if err != nil {
		t.Fatal(err)
	}
	deleter, err := memory.NewDir(root)
	if err != nil {
		t.Fatal(err)
	}
	sc := memory.MustParseScope("demo/race")
	data := []byte("object")
	s := sum32(data)
	cutoff := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := toucher.Put(ctx, sc, s, data); err != nil {
		t.Fatal(err)
	}

	checked, release, deleted := make(chan struct{}), make(chan struct{}), make(chan bool, 1)
	memory.SetDirHook(deleter, func(stage string) {
		if stage == "checked" {
			close(checked)
			<-release
		}
	})
	memory.SetDirChtimes(toucher, func(name string, atime, mtime time.Time) error {
		// The path was resolved; now a Delete moves the file, finds its
		// time old and is about to remove it; only then is the time set.
		go func() {
			ok, err := deleter.Delete(ctx, sc, s, cutoff)
			if err != nil {
				t.Error(err)
			}
			deleted <- ok
		}()
		<-checked
		moved, err := filepath.Glob(name + ".del-*")
		if err != nil || len(moved) != 1 {
			t.Errorf("moved files = %v, %v", moved, err)
			close(release)
			return nil
		}
		if err := os.Chtimes(moved[0], atime, mtime); err != nil {
			t.Error(err)
		}
		close(release)
		return nil
	})
	err = toucher.Touch(ctx, sc, s, cutoff)
	if !<-deleted {
		t.Fatal("Delete did not remove the object")
	}
	if !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Touch of an object removed meanwhile = %v, want ErrNotFound", err)
	}
	if _, err := toucher.Get(ctx, sc, s); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Get = %v, want ErrNotFound", err)
	}
}

// TestDirTouchReplacedAndFailing: a file replaced by one with an older time
// while its time is being set is touched again; a failing Chtimes is
// reported.
func TestDirTouchReplacedAndFailing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d, err := memory.NewDir(t.TempDir() + "/store")
	if err != nil {
		t.Fatal(err)
	}
	sc := memory.MustParseScope("demo/race")
	data := []byte("object")
	s := sum32(data)
	cutoff := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := d.Put(ctx, sc, s, data); err != nil {
		t.Fatal(err)
	}

	calls := 0
	memory.SetDirChtimes(d, func(name string, atime, mtime time.Time) error {
		calls++
		if err := os.Chtimes(name, atime, mtime); err != nil {
			return err
		}
		if calls == 1 { // a file with a fresh time takes its place
			tmp := name + ".new"
			if err := os.WriteFile(tmp, data, 0o600); err != nil {
				return err
			}
			return os.Rename(tmp, name)
		}
		return nil
	})
	if err := d.Touch(ctx, sc, s, cutoff); err != nil || calls != 2 {
		t.Fatalf("Touch = %v after %d calls, want nil after 2", err, calls)
	}
	if deleted, err := d.Delete(ctx, sc, s, cutoff); err != nil || deleted {
		t.Fatalf("Delete of a touched object = %v, %v; want false", deleted, err)
	}

	failure := errors.New("chtimes failed")
	memory.SetDirChtimes(d, func(string, time.Time, time.Time) error { return failure })
	if err := d.Touch(ctx, sc, s, cutoff.Add(time.Hour)); !errors.Is(err, failure) {
		t.Fatalf("Touch with a failing Chtimes = %v, want %v", err, failure)
	}
}

// TestDirPutFailure: a Put that cannot write reports the error.
func TestDirPutFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir() + "/store"
	d, err := memory.NewDir(root)
	if err != nil {
		t.Fatal(err)
	}
	sc := memory.MustParseScope("demo/bad")
	data := []byte("object")
	s := sum32(data)
	// A file where the directory for the object belongs.
	fan := filepath.Join(root, "demo", "bad", ".blobs", hex.EncodeToString(s[:1]))
	if err := os.MkdirAll(filepath.Dir(fan), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fan, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Put(ctx, sc, s, data); err == nil {
		t.Fatal("Put below a file succeeded")
	}
}
