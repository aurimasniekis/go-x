package sqlmigrate

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	snapshotPrefix = "pre-migrate-"
	snapshotSuffix = ".db"
	// snapshotStamp is fixed width, so names sort by time.
	snapshotStamp = "20060102T150405.000000Z"
)

type snapshotConfig struct {
	dir  string
	keep int
	take func(ctx context.Context, dst string) error
}

func (c *snapshotConfig) validate() error {
	switch {
	case c.dir == "":
		return fmt.Errorf("%w: WithSnapshots: empty directory", ErrInvalid)
	case c.keep < 1:
		return fmt.Errorf("%w: WithSnapshots: keep %d, want at least 1", ErrInvalid, c.keep)
	case c.take == nil:
		return fmt.Errorf("%w: WithSnapshots: nil snapshot function", ErrInvalid)
	}
	return nil
}

// hook builds the WithBeforeApply function: take a snapshot, prune, then
// call next when set.
func (c *snapshotConfig) hook(now func() time.Time, logger *slog.Logger, next func(ctx context.Context, from, to int64) error) func(ctx context.Context, from, to int64) error {
	return func(ctx context.Context, from, to int64) error {
		if err := os.MkdirAll(c.dir, 0o750); err != nil {
			return fmt.Errorf("snapshot directory: %w", err)
		}
		name := fmt.Sprintf("%s%s-v%d-to-v%d%s", snapshotPrefix, now().UTC().Format(snapshotStamp), from, to, snapshotSuffix)
		path := filepath.Join(c.dir, name)
		if err := c.take(ctx, path); err != nil {
			return fmt.Errorf("snapshot %s: %w", path, err)
		}
		if logger != nil {
			logger.LogAttrs(ctx, slog.LevelInfo, "sqlmigrate: pre-migration snapshot written",
				slog.String("path", path), slog.Int64("from", from), slog.Int64("to", to))
		}
		pruneSnapshots(ctx, c.dir, c.keep, logger)
		if next != nil {
			return next(ctx, from, to)
		}
		return nil
	}
}

// pruneSnapshots removes the oldest snapshot files in dir until keep remain.
// Names sort by their timestamp. A file that cannot be removed is logged
// and left, since a failed prune must not stop a migration.
func pruneSnapshots(ctx context.Context, dir string, keep int, logger *slog.Logger) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if !e.IsDir() && strings.HasPrefix(n, snapshotPrefix) && strings.HasSuffix(n, snapshotSuffix) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	for len(names) > keep {
		path := filepath.Join(dir, names[0])
		names = names[1:]
		if err := os.Remove(path); err != nil {
			if logger != nil {
				logger.LogAttrs(ctx, slog.LevelWarn, "sqlmigrate: prune snapshot failed",
					slog.String("path", path), slog.Any("error", err))
			}
			continue
		}
		if logger != nil {
			logger.LogAttrs(ctx, slog.LevelInfo, "sqlmigrate: old snapshot pruned", slog.String("path", path))
		}
	}
}

// WithSnapshots takes a snapshot of the database before each Up that has
// migrations to apply, and keeps only the newest keep snapshots.
//
// take writes a consistent copy of the database to the new file dst; for
// SQLite it is (*sqlitedb.DB).Snapshot, or a function running
// "VACUUM INTO". The file is dir/pre-migrate-<UTC time>-v<from>-to-v<to>.db,
// where the time comes from the Migrator's clock (WithClock); dir is
// created when missing. After a snapshot succeeded, the oldest files in dir
// named pre-migrate-*.db beyond keep are removed; other files are left
// alone, and a file that cannot be removed is logged and ignored. Use a
// directory of its own.
//
// When take fails, Up applies nothing and returns the error wrapped. A
// snapshot is taken even for a new database (from is 0); skip that in a
// WithBeforeApply hook of your own if you do not want it. When both options
// are set, the snapshot is taken first, then the hook runs.
//
// New returns ErrInvalid for an empty dir, keep below 1 or a nil take.
func WithSnapshots(dir string, keep int, take func(ctx context.Context, dst string) error) Option {
	return func(o *options) { o.snapshots = &snapshotConfig{dir: dir, keep: keep, take: take} }
}
