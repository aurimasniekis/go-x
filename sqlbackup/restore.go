package sqlbackup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/fsguard"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

const (
	// safetyInfix marks the copies of files a restore replaced.
	safetyInfix = ".pre-restore-"
	// stagingPrefix starts the name of the directory a restore works in.
	stagingPrefix = ".restore-"
)

// Restored reports what a restore did.
type Restored struct {
	// Manifest is the manifest of the restored backup.
	Manifest Manifest
	// SafetyCopy is the path the replaced database was kept at, "" when
	// there was none. A -wal or -journal file that still belonged to it is
	// next to it, so SQLite can open the copy.
	SafetyCopy string
	// Files are the extra files restored from a bundle.
	Files []RestoredFile
}

// RestoredFile is one extra file a restore wrote.
type RestoredFile struct {
	// Path is the restored file.
	Path string
	// SafetyCopy is where the replaced file was kept, "" when there was
	// none.
	SafetyCopy string
}

// RestoreBundle puts the database and extra files of the bundle made by
// [Manager.Bundle] into the data directory of a stopped application: the
// database at dbPath, the extra files at their names below dbPath's
// directory.
//
// Everything is first unpacked into that directory and checked as
// [Manager.Verify] does; nothing is touched before all of it passed. Then
// each file is replaced by an atomic rename, the database last. The replaced
// files are kept next to the new ones with ".pre-restore-<UTC time>" added to
// their names; remove them when you no longer need them. The -wal, -shm and
// -journal files of the old database never stay next to the new one.
//
// What a crashed restore left in the data directory, directories named
// ".restore-" and a number, is removed first, under the rules of
// [Manager.CreateIn].
//
// The application must be stopped. A running one is detected, with an error
// wrapping [ErrLive], when it holds the lock of sqlitedb.WithLock (Unix) or
// has the database open in WAL mode or in a transaction; an idle connection
// in another journal mode cannot be seen. The lock is held while restoring.
//
// It returns an error wrapping [ErrLive], [ErrBundle], [ErrManifest],
// [ErrMismatch] or [ErrIntegrity], [ErrInvalidOption] for a target that is
// not a regular file, or a file system error. After a file
// system error while replacing, some files may be new and others old; the
// safety copies hold the old ones, and running the restore again is safe.
func (m *Manager) RestoreBundle(ctx context.Context, bundle, dbPath string) (Restored, error) {
	return m.restore(ctx, dbPath, func(staging string) ([]indexEntry, error) {
		return m.unpack(ctx, bundle, staging)
	})
}

// RestoreBackup is [Manager.RestoreBundle] for a plain backup, such as one
// taken before a migration: it verifies the backup and puts a copy of it at
// dbPath. The backup stays.
func (m *Manager) RestoreBackup(ctx context.Context, backup, dbPath string) (Restored, error) {
	return m.restore(ctx, dbPath, func(staging string) ([]indexEntry, error) {
		man, err := ReadManifest(backup)
		if err != nil {
			return nil, err
		}
		data, err := encodeManifest(man)
		if err != nil {
			return nil, err
		}
		src, err := os.Open(backup)
		if err != nil {
			return nil, fmt.Errorf("sqlbackup: %w", err)
		}
		defer func() { _ = src.Close() }()
		db := filepath.Join(staging, entryDatabase)
		err = writeNew(db, m.mode(), func(w io.Writer) error {
			_, _, err := copySum(ctx, w, src)
			return err
		})
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(ManifestPath(db), data, m.mode()); err != nil {
			return nil, fmt.Errorf("sqlbackup: %w", err)
		}
		return nil, nil
	})
}

func stagedFile(staging string, i int) string {
	return filepath.Join(staging, "files", strconv.Itoa(i))
}

// restore locks dbPath, has stage fill a staging directory next to it,
// verifies the result and swaps it in.
func (m *Manager) restore(ctx context.Context, dbPath string, stage func(staging string) ([]indexEntry, error)) (Restored, error) {
	dbPath, err := resolve(dbPath)
	if err != nil {
		return Restored{}, err
	}
	dir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Restored{}, fmt.Errorf("sqlbackup: %w", err)
	}
	lock, err := fsguard.AcquireLock(dbPath + ".lock")
	switch {
	case errors.Is(err, fsguard.ErrLocked):
		return Restored{}, fmt.Errorf("%w: %w", ErrLive, err)
	case errors.Is(err, fsguard.ErrUnsupported):
	case err != nil:
		return Restored{}, fmt.Errorf("sqlbackup: %w", err)
	default:
		defer func() { _ = lock.Close() }()
	}

	m.removeLeftovers(ctx, dir, stagingPrefix)
	staging, done, err := m.newStaging(ctx, dir, stagingPrefix)
	if err != nil {
		return Restored{}, err
	}
	defer done()
	index, err := stage(staging)
	if err != nil {
		return Restored{}, err
	}
	staged := filepath.Join(staging, entryDatabase)
	man, err := m.Verify(ctx, staged)
	if err != nil {
		return Restored{}, err
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return Restored{}, fmt.Errorf("sqlbackup: %w", err)
	}
	defer func() { _ = root.Close() }()
	if err := checkTargets(root, filepath.Base(dbPath), index); err != nil {
		return Restored{}, err
	}
	mode := m.mode()
	fi, err := os.Stat(dbPath)
	switch {
	case err == nil:
		if !fi.Mode().IsRegular() {
			return Restored{}, fmt.Errorf("%w: %s is not a regular file", ErrInvalidOption, dbPath)
		}
		mode = fi.Mode().Perm()
		if fi.Size() > 0 {
			if err := m.release(ctx, dbPath); err != nil {
				return Restored{}, err
			}
		}
	case !errors.Is(err, fs.ErrNotExist):
		return Restored{}, fmt.Errorf("sqlbackup: %w", err)
	}
	if err := os.Chmod(staged, mode); err != nil {
		return Restored{}, fmt.Errorf("sqlbackup: %w", err)
	}
	// Last chance to cancel: from here on the files change.
	if err := ctx.Err(); err != nil {
		return Restored{}, fmt.Errorf("sqlbackup: %w", err)
	}

	suffix, err := safetySuffix(root, m.time().Format(stampLayout), filepath.Base(dbPath), index)
	if err != nil {
		return Restored{}, err
	}
	res := Restored{Manifest: man}
	for i, e := range index {
		rf, err := replaceExtra(root, filepath.Base(staging), i, e.Name, suffix)
		if err != nil {
			return res, err
		}
		res.Files = append(res.Files, rf)
	}
	if res.SafetyCopy, err = swapDatabase(staged, dbPath, dbPath+suffix); err != nil {
		return res, err
	}
	m.log().InfoContext(ctx, "sqlbackup: restored", "database", dbPath, "safety_copy", res.SafetyCopy, "files", len(res.Files))
	return res, nil
}

// resolve makes path absolute and follows it when it is a symbolic link, so
// that the file it points to is replaced, not the link.
func resolve(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("%w: empty database path", ErrInvalidOption)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("sqlbackup: %w", err)
	}
	target, err := filepath.EvalSymlinks(abs)
	switch {
	case err == nil:
		return target, nil
	case errors.Is(err, fs.ErrNotExist):
		return abs, nil
	default:
		return "", fmt.Errorf("sqlbackup: %w", err)
	}
}

// checkTargets refuses extra files that would replace the database, its side
// files, a directory or a link, before anything is changed.
func checkTargets(root *os.Root, base string, index []indexEntry) error {
	reserved := map[string]bool{base: true, base + "-wal": true, base + "-shm": true, base + "-journal": true, base + ".lock": true}
	for _, e := range index {
		first, _, _ := strings.Cut(e.Name, "/")
		if reserved[first] {
			return fmt.Errorf("%w: file %q would replace a database file", ErrBundle, e.Name)
		}
		fi, err := root.Lstat(e.Name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return fmt.Errorf("sqlbackup: %w", err)
		case !fi.Mode().IsRegular():
			return fmt.Errorf("%w: %s is not a regular file", ErrInvalidOption, e.Name)
		}
	}
	return nil
}

// release checks that no other connection uses the database, by taking
// SQLite's exclusive lock, and lets SQLite fold the WAL into the file. A
// damaged database, which a restore is often meant to replace, passes.
func (m *Manager) release(ctx context.Context, dbPath string) error {
	dsn, err := fileURI(dbPath, "mode=rw")
	if err != nil {
		return err
	}
	db, err := sql.Open(m.driverName(), dsn)
	if err != nil {
		return fmt.Errorf("sqlbackup: open %s: %w", dbPath, err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		"PRAGMA busy_timeout = 0",
		"PRAGMA locking_mode = EXCLUSIVE",
		"BEGIN EXCLUSIVE",
		"SELECT count(*) FROM sqlite_master",
		"COMMIT",
	} {
		_, err := db.ExecContext(ctx, q)
		switch {
		case err == nil:
		case sqlitedb.IsBusy(err):
			return fmt.Errorf("%w: %s: %w", ErrLive, dbPath, err)
		case sqlitedb.IsCorrupt(err):
			m.log().WarnContext(ctx, "sqlbackup: replacing a damaged database", "database", dbPath, "error", err)
			return nil
		default:
			return fmt.Errorf("sqlbackup: check that %s is not in use: %w", dbPath, err)
		}
	}
	return nil
}

// safetySuffix returns a suffix for safety copies that no file uses yet.
func safetySuffix(root *os.Root, stamp, base string, index []indexEntry) (string, error) {
	names := []string{base, base + "-wal", base + "-journal"}
	for _, e := range index {
		names = append(names, e.Name)
	}
	suffix := safetyInfix + stamp
	for i := 2; ; i++ {
		taken := false
		for _, n := range names {
			_, err := root.Lstat(n + suffix)
			if err == nil {
				taken = true
				break
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return "", fmt.Errorf("sqlbackup: %w", err)
			}
		}
		if !taken {
			return suffix, nil
		}
		suffix = safetyInfix + stamp + "-" + strconv.Itoa(i)
	}
}

// keep gives the file name a second name, without a moment in which name is
// missing. It copies where hard links do not work.
func keep(root *os.Root, name, safety string) error {
	if err := root.Link(name, safety); err == nil {
		return nil
	}
	return copyInRoot(root, name, safety)
}

// copyInRoot copies name to the new file safety and syncs it.
func copyInRoot(root *os.Root, name, safety string) error {
	src, err := root.Open(name)
	if err != nil {
		return fmt.Errorf("sqlbackup: %w", err)
	}
	defer func() { _ = src.Close() }()
	fi, err := src.Stat()
	if err != nil {
		return fmt.Errorf("sqlbackup: %w", err)
	}
	dst, err := root.OpenFile(safety, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
	if err != nil {
		return fmt.Errorf("sqlbackup: %w", err)
	}
	_, err = io.Copy(dst, src)
	if serr := dst.Sync(); err == nil {
		err = serr
	}
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("sqlbackup: keep %s: %w", name, err)
	}
	return nil
}

func replaceExtra(root *os.Root, staging string, i int, name, suffix string) (RestoredFile, error) {
	local := filepath.FromSlash(name)
	out := RestoredFile{Path: filepath.Join(root.Name(), local)}
	parent := filepath.Dir(local)
	if err := root.MkdirAll(parent, 0o700); err != nil {
		return out, fmt.Errorf("sqlbackup: %w", err)
	}
	_, err := root.Lstat(local)
	switch {
	case err == nil:
		if err := keep(root, local, local+suffix); err != nil {
			return out, err
		}
		out.SafetyCopy = out.Path + suffix
	case !errors.Is(err, fs.ErrNotExist):
		return out, fmt.Errorf("sqlbackup: %w", err)
	}
	if err := root.Rename(filepath.Join(staging, "files", strconv.Itoa(i)), local); err != nil {
		return out, fmt.Errorf("sqlbackup: replace %s: %w", name, err)
	}
	return out, syncDir(filepath.Join(root.Name(), parent))
}

// swapDatabase moves staged to dbPath, keeping the old database at safety.
// The old side files are gone before the new database appears: SQLite would
// apply a leftover WAL to it.
func swapDatabase(staged, dbPath, safety string) (string, error) {
	dir := filepath.Dir(dbPath)
	found, err := exists(dbPath)
	if err != nil {
		return "", err
	}
	kept := ""
	if found {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return "", fmt.Errorf("sqlbackup: %w", err)
		}
		err = keep(root, filepath.Base(dbPath), filepath.Base(safety))
		_ = root.Close()
		if err != nil {
			return "", err
		}
		kept = safety
	}
	for _, side := range []string{"-wal", "-journal"} {
		fi, err := os.Lstat(dbPath + side)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return kept, fmt.Errorf("sqlbackup: %w", err)
		case fi.Size() == 0:
			err = os.Remove(dbPath + side)
		default:
			// Kept even without a database, rather than thrown away.
			err = os.Rename(dbPath+side, safety+side)
		}
		if err != nil {
			return kept, fmt.Errorf("sqlbackup: %w", err)
		}
	}
	if err := os.Remove(dbPath + "-shm"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return kept, fmt.Errorf("sqlbackup: %w", err)
	}
	if err := syncDir(dir); err != nil {
		return kept, err
	}
	if err := os.Rename(staged, dbPath); err != nil {
		return kept, fmt.Errorf("sqlbackup: replace %s: %w", dbPath, err)
	}
	return kept, syncDir(dir)
}
