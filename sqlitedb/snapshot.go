package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Snapshot writes a consistent copy of the database to the new file dst with
// VACUUM INTO, on a dedicated connection, so neither the writer nor the
// readers are tied up while it runs. The copy is compacted, contains every
// transaction committed before it started, and gets the configured file
// mode ([WithFileMode]). Writers keep working during the snapshot.
//
// Snapshot returns an error wrapping [fs.ErrExist] when dst already exists,
// [ErrInvalidPath] for a dst [Open] would refuse, and a wrapped driver error
// otherwise; a partly written dst is removed. Cancel ctx to stop it, if the
// driver supports interrupting statements.
func (db *DB) Snapshot(ctx context.Context, dst string) error {
	abs, err := cleanPath(dst)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(abs); err == nil {
		return fmt.Errorf("sqlitedb: snapshot %s: %w", abs, fs.ErrExist)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("sqlitedb: snapshot: %w", err)
	}
	if err := makeDir(filepath.Dir(abs), db.cfg.fileMode); err != nil {
		return err
	}
	c := sql.OpenDB(db.snapshot)
	c.SetMaxOpenConns(1)
	defer func() { _ = c.Close() }()
	if _, err := c.ExecContext(ctx, "VACUUM INTO ?", abs); err != nil {
		_ = os.Remove(abs)
		return fmt.Errorf("sqlitedb: snapshot: %w", err)
	}
	if err := os.Chmod(abs, db.cfg.fileMode); err != nil {
		return fmt.Errorf("sqlitedb: snapshot: %w", err)
	}
	return nil
}
