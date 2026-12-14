package memory

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/fsguard"
)

// Dir is a filesystem backend implementing [Blobs], [BlobLister] and [Heads].
// Create it with [NewDir].
//
// Layout below the root, per scope "a/b": a/b/.blobs/<2 hex>/<64 hex> for
// content (its modification time is the [BlobLister] touch time) and
// a/b/.head for the head, replaced atomically under an exclusive
// file lock (a/b/.head.lock), so several processes on one host can share a
// root. The root must be private (mode 0700, owned by the user) and on a
// local filesystem: network filesystems do not keep file locks.
//
// Dir is safe for concurrent use. Its methods do local file I/O; they honor a
// canceled context only between steps.
type Dir struct {
	root  string
	clock clock.Clock
	locks sync.Map // scope string -> *sync.Mutex

	// hook, when set (tests only), is called at named points of Put and Delete.
	hook func(stage string)

	// chtimes sets a file's times (tests replace it).
	chtimes func(name string, atime, mtime time.Time) error
}

// DirOption configures [NewDir].
type DirOption func(*Dir)

// WithDirClock sets the clock used to wait for another process's lock
// (default [clock.System]).
func WithDirClock(c clock.Clock) DirOption { return func(d *Dir) { d.clock = c } }

// NewDir returns a backend rooted at root, creating it with mode 0700 when
// missing. It fails when root is not private ([fsguard.CheckPrivate]) or is on
// a network filesystem ([fsguard.CheckLocal]).
func NewDir(root string, opts ...DirOption) (*Dir, error) {
	if root == "" {
		return nil, fmt.Errorf("%w: empty directory", ErrInvalidOption)
	}
	if err := fsguard.PrepareDir(root); err != nil {
		return nil, fmt.Errorf("memory: %w", err)
	}
	if err := fsguard.CheckLocal(root); err != nil {
		return nil, fmt.Errorf("memory: %w", err)
	}
	d := &Dir{root: root, clock: clock.System(), chtimes: os.Chtimes}
	for _, o := range opts {
		o(d)
	}
	if d.clock == nil {
		return nil, fmt.Errorf("%w: nil clock", ErrInvalidOption)
	}
	return d, nil
}

// path is the file for parts below scope's directory. The scope is checked,
// and the joined path must stay below the root.
func (d *Dir) path(scope Scope, parts ...string) (string, error) {
	if err := checkBackendScope(scope); err != nil {
		return "", err
	}
	rel := filepath.Join(append(slices.Clone([]string(scope)), parts...)...)
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%w: %s", ErrInvalidScope, scope)
	}
	return filepath.Join(d.root, filepath.Clean("/"+rel)), nil
}

func (d *Dir) blobPath(scope Scope, s sum) (string, error) {
	h := hexOf(s)
	return d.path(scope, ".blobs", h[:2], h)
}

func ctxErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	return nil
}

// Put implements [Blobs]: an existing file is left alone; a new one is
// written atomically with mode 0600.
func (d *Dir) Put(ctx context.Context, scope Scope, s [32]byte, data []byte) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	p, err := d.blobPath(scope, s)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(p); err == nil {
		return nil
	}
	if err := mkdirSynced(filepath.Dir(p)); err != nil {
		return err
	}
	d.at("put-checked")
	if err := writeNew(p, data); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	return nil
}

// writeNew writes data to a temporary file and links it to p, which is left
// alone when it exists: the object a concurrent Put or Touch made (with its
// touch time) must not be replaced by one with a fresh time. Like
// [fsguard.WriteFileSync], it syncs the file and the directory, and applies
// mode 0600 exactly.
func writeNew(p string, data []byte) (err error) {
	dir := filepath.Dir(p)
	f, err := os.CreateTemp(dir, "."+filepath.Base(p)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
		}
		_ = os.Remove(tmp)
	}()
	if _, err = f.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err = f.Chmod(0o600); err != nil {
		return fmt.Errorf("chmod %s: %w", tmp, err)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", tmp, err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp, err)
	}
	if err = os.Link(tmp, p); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("link %s to %s: %w", tmp, p, err)
	}
	err = nil
	if err = fsguard.FsyncDir(dir); err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}

// Get implements [Blobs], verifying the content.
func (d *Dir) Get(ctx context.Context, scope Scope, s [32]byte) ([]byte, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	p, err := d.blobPath(scope, s)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		// Maintain may be checking the object under its tombstone name;
		// when that is gone too, it was either deleted or put back.
		data, err = os.ReadFile(p + tombSuffix)
		if errors.Is(err, fs.ErrNotExist) {
			data, err = os.ReadFile(p)
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: blob %s in %s", ErrNotFound, hexOf(s), scope)
	}
	if err != nil {
		return nil, fmt.Errorf("memory: %w", err)
	}
	if hashOf(data) != s {
		return nil, fmt.Errorf("%w: blob %s in %s", ErrCorrupt, hexOf(s), scope)
	}
	return data, nil
}

// List implements [BlobLister].
func (d *Dir) List(ctx context.Context, scope Scope) iter.Seq2[[32]byte, error] {
	return func(yield func([32]byte, error) bool) {
		base, err := d.path(scope, ".blobs")
		if err != nil {
			yield(sum{}, err)
			return
		}
		fans, err := os.ReadDir(base)
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		if err != nil {
			yield(sum{}, fmt.Errorf("memory: %w", err))
			return
		}
		for _, fan := range fans {
			if err := ctxErr(ctx); err != nil {
				yield(sum{}, err)
				return
			}
			if !fan.IsDir() || len(fan.Name()) != 2 {
				continue
			}
			ents, err := os.ReadDir(filepath.Join(base, fan.Name()))
			if err != nil {
				yield(sum{}, fmt.Errorf("memory: %w", err))
				return
			}
			for _, e := range ents {
				var s sum
				if n := e.Name(); len(n) != 64 || !strings.HasPrefix(n, fan.Name()) {
					continue
				} else if _, err := hex.Decode(s[:], []byte(n)); err != nil {
					continue
				}
				if !yield(s, nil) {
					return
				}
			}
		}
	}
}

// tombSuffix names an object while Delete decides whether to remove it.
const tombSuffix = ".del"

// claimName is a name only one Delete uses: p, the tombstone suffix and a
// random token.
func claimName(p string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("memory: %w", err)
	}
	return p + tombSuffix + "-" + hex.EncodeToString(b[:]), nil
}

func (d *Dir) at(stage string) {
	if d.hook != nil {
		d.hook(stage)
	}
}

// Touch implements [BlobLister]: it sets the file's modification time to at
// (when later than the current one).
func (d *Dir) Touch(ctx context.Context, scope Scope, s [32]byte, at time.Time) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	p, err := d.blobPath(scope, s)
	if err != nil {
		return err
	}
	for range 3 {
		err := d.touchFile(p, at)
		if err == nil {
			return nil
		}
		if errors.Is(err, errReplaced) {
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("memory: %w", err)
		}
		// A concurrent Delete holds the object under its tombstone name:
		// take it back (an atomic rename, so the Delete sees it gone).
		if err := os.Rename(p+tombSuffix, p); err != nil {
			break
		}
	}
	return fmt.Errorf("%w: blob %s in %s", ErrNotFound, hexOf(s), scope)
}

// errReplaced reports that the file touched was replaced by one with an
// older time.
var errReplaced = errors.New("replaced")

// touchFile sets the modification time of the file at p to at, unless it is
// already later, and returns nil only when the file still at p has that time
// afterwards. Chtimes resolves the path and sets the time on the file in two
// steps, so a Delete that renames the file in between has the time set on a
// file it has already looked at (and is about to remove): only a file found
// at p after the change is known to be seen by every later Delete.
func (d *Dir) touchFile(p string, at time.Time) error {
	info, err := os.Lstat(p)
	if err != nil {
		return err //nolint:wrapcheck // the caller checks the cause
	}
	if !at.After(info.ModTime()) {
		return nil
	}
	if err := d.chtimes(p, at, at); err != nil {
		return err
	}
	info, err = os.Lstat(p)
	if err != nil {
		return err //nolint:wrapcheck // the caller checks the cause
	}
	if at.After(info.ModTime()) {
		return errReplaced
	}
	return nil
}

// Delete implements [BlobLister]. The file is first renamed to a tombstone,
// which a concurrent Touch can rename back. The tombstone's name is shared by
// every Delete of the object, so Delete then claims the content by renaming
// the tombstone to a name of its own: only the claimant checks the time and
// removes, and what it removes is what it checked. (Checking the shared
// tombstone and removing it later could remove another Delete's tombstone,
// which held content a Touch had just saved.)
func (d *Dir) Delete(ctx context.Context, scope Scope, s [32]byte, before time.Time) (bool, error) {
	if err := ctxErr(ctx); err != nil {
		return false, err
	}
	p, err := d.blobPath(scope, s)
	if err != nil {
		return false, err
	}
	tomb := p + tombSuffix
	if err := os.Rename(p, tomb); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("memory: %w", err)
	}
	d.at("tombstoned")
	own, err := claimName(p)
	if err != nil {
		return false, err
	}
	if err := os.Rename(tomb, own); errors.Is(err, fs.ErrNotExist) {
		return false, nil // a Touch took it back, or another Delete holds it
	} else if err != nil {
		return false, fmt.Errorf("memory: %w", err)
	}
	info, err := os.Lstat(own)
	if err == nil && info.ModTime().Before(before) {
		d.at("checked")
		if err := os.Remove(own); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("memory: %w", err)
		}
		return true, nil
	}
	// Touched meanwhile (or unreadable): put it back, unless a Put already did.
	if lerr := os.Link(own, p); lerr != nil && !errors.Is(lerr, fs.ErrExist) && !errors.Is(lerr, fs.ErrNotExist) {
		return false, fmt.Errorf("memory: %w", lerr)
	}
	if err := os.Remove(own); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("memory: %w", err)
	}
	if err != nil {
		return false, fmt.Errorf("memory: %w", err)
	}
	return false, nil
}

// mkdirSynced creates dir and its missing parents, syncing each parent
// whose entries changed so that the directories survive a crash.
func mkdirSynced(dir string) error {
	if _, err := os.Lstat(dir); err == nil {
		return nil
	}
	var created []string
	for p := dir; ; p = filepath.Dir(p) {
		if _, err := os.Lstat(p); err == nil || filepath.Dir(p) == p {
			break
		}
		created = append(created, p)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	for _, p := range created {
		if err := fsguard.FsyncDir(filepath.Dir(p)); err != nil {
			return fmt.Errorf("memory: %w", err)
		}
	}
	return nil
}

// Head implements [Heads].
func (d *Dir) Head(ctx context.Context, scope Scope) (string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	p, err := d.path(scope, ".head")
	if err != nil {
		return "", err
	}
	return readHead(p)
}

func readHead(p string) (string, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("memory: %w", err)
	}
	return string(bytes.TrimSpace(b)), nil
}

// Swap implements [Heads]: under the scope's in-process mutex and file lock
// it compares the head file with old and atomically replaces it. While
// another process holds the lock, Swap waits (up to the context's deadline).
func (d *Dir) Swap(ctx context.Context, scope Scope, old, next string) error {
	if next == "" {
		return fmt.Errorf("%w: empty next revision", ErrInvalidOption)
	}
	dir, err := d.path(scope)
	if err != nil {
		return err
	}
	lockPath, err := d.path(scope, ".head.lock")
	if err != nil {
		return err
	}
	p, err := d.path(scope, ".head")
	if err != nil {
		return err
	}
	mu, _ := d.locks.LoadOrStore(scope.String(), &sync.Mutex{})
	m, _ := mu.(*sync.Mutex)
	m.Lock()
	defer m.Unlock()
	if err := mkdirSynced(dir); err != nil {
		return err
	}
	lock, err := d.acquire(ctx, lockPath)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	cur, err := readHead(p)
	if err != nil {
		return err
	}
	if cur != old {
		return fmt.Errorf("%w: %s", ErrHeadMoved, scope)
	}
	if err := fsguard.WriteFileSync(p, []byte(next+"\n"), 0o600); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	return nil
}

func (d *Dir) acquire(ctx context.Context, p string) (*fsguard.Lock, error) {
	wait := time.Millisecond
	for {
		if err := ctxErr(ctx); err != nil {
			return nil, err
		}
		l, err := fsguard.AcquireLock(p)
		if err == nil {
			return l, nil
		}
		if !errors.Is(err, fsguard.ErrLocked) {
			return nil, fmt.Errorf("memory: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("memory: %w", ctx.Err())
		case <-d.clock.After(wait):
		}
		wait = min(2*wait, 50*time.Millisecond)
	}
}
