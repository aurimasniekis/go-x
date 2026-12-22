package sqlbackup

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Verify checks the backup at path: its manifest is valid, the file has the
// recorded size and SHA-256, it passes PRAGMA integrity_check (or
// quick_check with [WithQuickCheck]) and it has the recorded schema version.
// The backup is opened read-only and not changed.
//
// It returns the manifest, and an error wrapping [ErrManifest], [ErrMismatch]
// or [ErrIntegrity] for what is wrong, or a file system or driver error.
func (m *Manager) Verify(ctx context.Context, path string) (Manifest, error) {
	man, err := ReadManifest(path)
	if err != nil {
		return Manifest{}, err
	}
	if fi, err := os.Stat(path + "-wal"); err == nil && fi.Size() > 0 {
		return man, fmt.Errorf("%w: %s was opened and written to: it has a -wal file", ErrMismatch, path)
	}
	size, sum, err := fileSum(ctx, path)
	if err != nil {
		return man, err
	}
	if size != man.Size {
		return man, fmt.Errorf("%w: size %d, manifest says %d", ErrMismatch, size, man.Size)
	}
	if sum != man.SHA256 {
		return man, fmt.Errorf("%w: SHA-256 differs", ErrMismatch)
	}
	if err := m.integrity(ctx, path); err != nil {
		return man, err
	}
	version, err := m.schemaVersion(ctx, path)
	if err != nil {
		return man, err
	}
	if version != man.SchemaVersion {
		return man, fmt.Errorf("%w: schema version %d, manifest says %d", ErrMismatch, version, man.SchemaVersion)
	}
	return man, nil
}

// fileURI is the SQLite "file:" URI of path.
func fileURI(path, query string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("sqlbackup: %w", err)
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return "file:" + (&url.URL{Path: p}).EscapedPath() + "?" + query, nil
}

// openCopy opens a database file that nothing else writes to. immutable
// keeps SQLite from creating -wal and -shm files next to it.
func (m *Manager) openCopy(path string) (*sql.DB, error) {
	dsn, err := fileURI(path, "mode=ro&immutable=1")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open(m.driverName(), dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlbackup: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// classify turns a driver error about a damaged file into ErrIntegrity.
func classify(op string, err error) error {
	if sqlitedb.IsCorrupt(err) {
		return fmt.Errorf("%w: %w: %s: %w", ErrIntegrity, sqlitedb.ErrCorrupt, op, err)
	}
	return fmt.Errorf("sqlbackup: %s: %w", op, err)
}

func (m *Manager) integrity(ctx context.Context, path string) error {
	db, err := m.openCopy(path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	pragma := "integrity_check"
	if m.quick {
		pragma = "quick_check"
	}
	rows, err := db.QueryContext(ctx, "PRAGMA "+pragma)
	if err != nil {
		return classify(pragma, err)
	}
	defer func() { _ = rows.Close() }()
	var msgs []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return classify(pragma, err)
		}
		if len(msgs) < 5 {
			msgs = append(msgs, s)
		}
	}
	if err := rows.Err(); err != nil {
		return classify(pragma, err)
	}
	if len(msgs) != 1 || msgs[0] != "ok" {
		return fmt.Errorf("%w: %w: %s reported: %s", ErrIntegrity, sqlitedb.ErrCorrupt, pragma, strings.Join(msgs, "; "))
	}
	return nil
}

func (m *Manager) schemaVersion(ctx context.Context, path string) (int64, error) {
	db, err := m.openCopy(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = db.Close() }()
	table := m.migrationsTable()
	var columns int
	err = db.QueryRowContext(ctx,
		"SELECT count(*) FROM pragma_table_info(?) WHERE name = 'version'", table).Scan(&columns)
	if err != nil {
		return 0, classify("schema version", err)
	}
	if columns == 0 {
		return 0, nil
	}
	var version int64
	// table is an identifier, checked by New.
	err = db.QueryRowContext(ctx,
		"SELECT COALESCE(CAST(MAX(version) AS INTEGER), 0) FROM "+table).Scan(&version)
	if err != nil {
		return 0, classify("schema version", err)
	}
	return version, nil
}
