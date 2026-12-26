package sqlitedb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
)

// Snapshot writes a consistent copy of the database to the new file dst with
// VACUUM INTO, on a dedicated connection, so neither the writer nor the
// readers are tied up while it runs. The copy is compacted, contains every
// transaction committed before it started, and gets the configured file
// mode ([WithFileMode]). Writers keep working during the snapshot.
//
// Snapshot returns an error wrapping [ErrClosed] after [DB.Close], an error
// wrapping fs.ErrExist (via os.O_EXCL) when dst already exists,
// [ErrInvalidPath] for a dst [Open] would refuse, and a wrapped driver error
// otherwise; a partly written dst is removed. Cancel ctx to stop it, if the
// driver supports interrupting statements.
//
// Snapshot writes one file under the given name. For timestamped backups with
// retention, verification and restore, see
// [github.com/aurimasniekis/go-x/sqlbackup].
func (db *DB) Snapshot(ctx context.Context, dst string) error {
	if db.closed.Load() {
		return fmt.Errorf("sqlitedb: snapshot: %w", ErrClosed)
	}
	abs, err := cleanPath(dst)
	if err != nil {
		return err
	}
	if err := makeDir(filepath.Dir(abs), db.cfg.fileMode); err != nil {
		return err
	}
	// Create dst exclusively and with its final mode before SQLite writes
	// to it: no window with wider permissions, and no check-then-use gap.
	// VACUUM INTO accepts an existing empty file.
	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, db.cfg.fileMode)
	if err != nil {
		return fmt.Errorf("sqlitedb: snapshot %s: %w", abs, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(abs)
		return fmt.Errorf("sqlitedb: snapshot: %w", err)
	}
	if err := os.Chmod(abs, db.cfg.fileMode); err != nil {
		_ = os.Remove(abs)
		return fmt.Errorf("sqlitedb: snapshot: %w", err)
	}
	c := sql.OpenDB(db.snapshot)
	c.SetMaxOpenConns(1)
	defer func() { _ = c.Close() }()
	if _, err := c.ExecContext(ctx, "VACUUM INTO ?", abs); err != nil {
		_ = os.Remove(abs)
		return fmt.Errorf("sqlitedb: snapshot: %w", err)
	}
	return nil
}
