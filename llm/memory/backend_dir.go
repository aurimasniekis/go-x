package memory

import (
	"bytes"
	"context"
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
// content and a/b/.head for the head, replaced atomically under an exclusive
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
	d := &Dir{root: root, clock: clock.System()}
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
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	if err := fsguard.WriteFileSync(p, data, 0o600); err != nil {
		return fmt.Errorf("memory: %w", err)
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

// Delete implements [BlobLister].
func (d *Dir) Delete(ctx context.Context, scope Scope, s [32]byte) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	p, err := d.blobPath(scope, s)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("memory: %w", err)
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
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("memory: %w", err)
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
