package sqlbackup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Retention says which backups [Manager.Prune] keeps. A backup is removed
// only when every limit that is set allows it: with both, the newest KeepLast
// backups stay whatever their age, and younger backups stay however many
// there are. The newest backup is never removed. The zero value removes no
// backup.
type Retention struct {
	// Prefix limits the policy to the names [Manager.CreateIn] makes with
	// this prefix. Empty means every backup in the directory.
	Prefix string
	// KeepLast keeps that many of the newest backups; 0 sets no limit.
	KeepLast int
	// MaxAge keeps backups no older than this; 0 sets no limit.
	MaxAge time.Duration
}

func (r Retention) validate() error {
	if r.KeepLast < 0 || r.MaxAge < 0 {
		return fmt.Errorf("%w: negative retention", ErrInvalidOption)
	}
	return nil
}

// matches reports whether the file name belongs to the policy's prefix.
func (r Retention) matches(name string) bool {
	if r.Prefix == "" {
		return true
	}
	rest, ok := strings.CutPrefix(name, r.Prefix+"-")
	if !ok || len(rest) < len(stampLayout) {
		return false
	}
	_, err := time.Parse(stampLayout, rest[:len(stampLayout)])
	return err == nil
}

// List returns the backups in dir, newest first by their manifest's
// CreatedAt. A backup is a file with a valid manifest next to it and the size
// the manifest records; anything else is left out. List does not verify
// checksums. A missing dir has no backups. It returns a file system error
// when dir cannot be read.
func (m *Manager) List(ctx context.Context, dir string) ([]Backup, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sqlbackup: %w", err)
	}
	var out []Backup
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("sqlbackup: %w", err)
		}
		name, ok := strings.CutSuffix(e.Name(), ManifestSuffix)
		if !ok || !e.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, name)
		man, err := ReadManifest(path)
		if err != nil {
			continue
		}
		fi, err := os.Lstat(path)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() != man.Size {
			continue
		}
		out = append(out, Backup{Path: path, Manifest: man})
	}
	slices.SortFunc(out, func(a, b Backup) int {
		return cmp.Or(cmp.Compare(b.Manifest.CreatedAt, a.Manifest.CreatedAt), cmp.Compare(b.Path, a.Path))
	})
	return out, nil
}

// Prune removes the backups in dir that r does not keep, database copy and
// manifest, and returns the paths of the copies it removed. Only what
// [Manager.List] reports is considered: other files, backups with a damaged
// manifest or the wrong size, and safety copies of restores stay, and do not
// count towards KeepLast.
//
// With any valid r, also the zero value, Prune removes what crashed backups
// and bundles left in dir, as [Manager.CreateIn] does. Those directories are
// not in the returned paths, and failing to remove one is only logged.
//
// It returns an error wrapping [ErrInvalidOption] for negative limits, and
// the file system errors of the backups it could not remove after trying all
// of them.
func (m *Manager) Prune(ctx context.Context, dir string, r Retention) ([]string, error) {
	return m.prune(ctx, dir, r, "")
}

func (m *Manager) prune(ctx context.Context, dir string, r Retention, protect string) ([]string, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	m.removeLeftovers(ctx, dir, partialPrefix)
	if r.KeepLast == 0 && r.MaxAge == 0 {
		return nil, nil
	}
	all, err := m.List(ctx, dir)
	if err != nil {
		return nil, err
	}
	now := m.time()
	var (
		removed []string
		errs    []error
		n       int
	)
	for _, b := range all {
		if !r.matches(filepath.Base(b.Path)) {
			continue
		}
		n++
		switch {
		case n == 1, filepath.Base(b.Path) == filepath.Base(protect):
			continue
		case r.KeepLast > 0 && n <= r.KeepLast:
			continue
		case r.MaxAge > 0 && now.Sub(time.UnixMilli(b.Manifest.CreatedAt)) <= r.MaxAge:
			continue
		}
		// The manifest goes first: without it the copy is no longer
		// taken for a finished backup.
		if err := os.Remove(ManifestPath(b.Path)); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := os.Remove(b.Path); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, b.Path)
		m.log().InfoContext(ctx, "sqlbackup: backup pruned", "path", b.Path)
	}
	if len(errs) > 0 {
		return removed, fmt.Errorf("sqlbackup: prune: %w", errors.Join(errs...))
	}
	return removed, nil
}
