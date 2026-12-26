package sqlbackup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/fsguard"
)

const (
	// DefaultPrefix starts the file names of [Manager.CreateIn] when no
	// prefix is given.
	DefaultPrefix = "backup"
	// PreMigrationPrefix starts the file names of the backups taken by
	// [Manager.BeforeMigrate].
	PreMigrationPrefix = "pre-migration"

	backupSuffix = ".db"
)

// Source is a database that can write a consistent copy of itself to a new
// file while in use. *sqlitedb.DB is one.
type Source interface {
	// Snapshot writes the copy to dst, which does not exist yet.
	Snapshot(ctx context.Context, dst string) error
}

// Backup is one backup on disk.
type Backup struct {
	// Path is the database copy; its manifest is at [ManifestPath].
	Path string
	// Manifest describes the copy.
	Manifest Manifest
}

// Create copies the database of src to the new file dst and writes its
// manifest to [ManifestPath](dst), with metadata (which may be nil) in it.
// A missing directory is created with mode 0700.
//
// The copy is made under a temporary name and only appears as dst when it is
// complete and synced; the manifest is written last, so a backup with a
// manifest is a finished one. Create does not run the integrity check, see
// [Manager.Verify].
//
// It returns an error wrapping [ErrExists] when dst or its manifest exists,
// and the errors of the Source and the file system otherwise.
func (m *Manager) Create(ctx context.Context, src Source, dst string, metadata map[string]string) (Manifest, error) {
	dst, err := filepath.Abs(dst)
	if err != nil {
		return Manifest{}, fmt.Errorf("sqlbackup: %w", err)
	}
	for _, p := range []string{dst, ManifestPath(dst)} {
		found, err := exists(p)
		if err != nil {
			return Manifest{}, err
		}
		if found {
			return Manifest{}, fmt.Errorf("%w: %s", ErrExists, p)
		}
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Manifest{}, fmt.Errorf("sqlbackup: %w", err)
	}
	staging, done, err := m.newStaging(ctx, dir, partialPrefix)
	if err != nil {
		return Manifest{}, err
	}
	defer done()

	tmp := filepath.Join(staging, "database")
	if err := src.Snapshot(ctx, tmp); err != nil {
		return Manifest{}, fmt.Errorf("sqlbackup: snapshot: %w", err)
	}
	if err := syncFile(tmp); err != nil {
		return Manifest{}, err
	}
	man := Manifest{
		FormatVersion: FormatVersion,
		CreatedAt:     m.time().UnixMilli(),
		Metadata:      maps.Clone(metadata),
	}
	if man.SchemaVersion, err = m.schemaVersion(ctx, tmp); err != nil {
		return Manifest{}, err
	}
	if man.Size, man.SHA256, err = fileSum(ctx, tmp); err != nil {
		return Manifest{}, err
	}
	data, err := encodeManifest(man)
	if err != nil {
		return Manifest{}, err
	}
	if err := publish(tmp, dst); err != nil {
		return Manifest{}, err
	}
	if err := fsguard.WriteFileSync(ManifestPath(dst), data, m.mode()); err != nil {
		_ = os.Remove(dst)
		return Manifest{}, fmt.Errorf("sqlbackup: write manifest: %w", err)
	}
	m.log().InfoContext(ctx, "sqlbackup: backup written", "path", dst, "size", man.Size)
	return man, nil
}

// CreateIn is [Manager.Create] with a generated file name in dir:
// "<prefix>-<UTC time>.db", with "-2", "-3" and so on added when the name is
// taken. An empty prefix is [DefaultPrefix]. It returns an error wrapping
// [ErrInvalidOption] for a prefix with a path separator, and the errors of
// Create.
//
// It first removes what crashed backups and bundles left in dir: directories
// named ".partial-" and a number, never a symbolic link, in which nothing was
// written for 24 hours and whose lock is free. A backup that is still being
// written holds that lock, in whichever process, so it stays however long it
// takes. Platforms without flock remove nothing. A leftover that cannot be
// removed is only logged ([WithLogger]).
func (m *Manager) CreateIn(ctx context.Context, src Source, dir, prefix string, metadata map[string]string) (Backup, error) {
	if prefix == "" {
		prefix = DefaultPrefix
	}
	if strings.ContainsAny(prefix, "/\\") {
		return Backup{}, fmt.Errorf("%w: prefix %q", ErrInvalidOption, prefix)
	}
	// An empty dir is the working directory, as in the join below.
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Backup{}, fmt.Errorf("sqlbackup: %w", err)
	}
	m.removeLeftovers(ctx, abs, partialPrefix)
	base := prefix + "-" + m.time().Format(stampLayout)
	name := base + backupSuffix
	for i := 2; ; i++ {
		path, err := filepath.Abs(filepath.Join(dir, name))
		if err != nil {
			return Backup{}, fmt.Errorf("sqlbackup: %w", err)
		}
		man, err := m.Create(ctx, src, path, metadata)
		if err == nil {
			return Backup{Path: path, Manifest: man}, nil
		}
		// fs.ErrExist from the source is not a taken name.
		if !errors.Is(err, ErrExists) || errors.Is(err, fs.ErrExist) || i > 100 {
			return Backup{}, err
		}
		name = base + "-" + strconv.Itoa(i) + backupSuffix
	}
}

// BeforeMigrate returns a hook for sqlmigrate.WithBeforeApply that backs up
// src into dir before migrations are applied, under [PreMigrationPrefix] and
// with "from_version" and "to_version" metadata, and then prunes the older
// pre-migration backups in dir by keep. keep.Prefix is ignored, and the
// backup just taken is never removed. Manual and scheduled backups in the
// same directory are not touched.
//
// When the backup fails the hook returns the error, so no migration runs. A
// failure to prune is only logged ([WithLogger]). A new, empty database is
// backed up too.
func (m *Manager) BeforeMigrate(src Source, dir string, keep Retention) func(ctx context.Context, from, to int64) error {
	keep.Prefix = PreMigrationPrefix
	return func(ctx context.Context, from, to int64) error {
		if err := keep.validate(); err != nil {
			return err
		}
		b, err := m.CreateIn(ctx, src, dir, PreMigrationPrefix, map[string]string{
			"from_version": strconv.FormatInt(from, 10),
			"to_version":   strconv.FormatInt(to, 10),
		})
		if err != nil {
			return fmt.Errorf("sqlbackup: pre-migration backup: %w", err)
		}
		if _, err := m.prune(ctx, dir, keep, b.Path); err != nil {
			m.log().WarnContext(ctx, "sqlbackup: prune pre-migration backups", "dir", dir, "error", err)
		}
		return nil
	}
}
