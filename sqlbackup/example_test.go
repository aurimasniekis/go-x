package sqlbackup_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/sqlbackup"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlmigrate"
)

// A backup of a database that is in use, then a check of the copy.
func Example() {
	ctx := context.Background()
	dir, db, err := exampleDB(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	defer func() { _ = db.Close() }()

	m, err := sqlbackup.New()
	if err != nil {
		fmt.Println(err)
		return
	}
	b, err := m.CreateIn(ctx, db, filepath.Join(dir, "backups"), "nightly", map[string]string{"app": "1.4.0"})
	if err != nil {
		fmt.Println(err)
		return
	}
	man, err := m.Verify(ctx, b.Path)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("schema version", man.SchemaVersion)
	fmt.Println("app", man.Metadata["app"])
	// Output:
	// schema version 1
	// app 1.4.0
}

// Pack a backup and a configuration file, and restore both into the data
// directory of a stopped application.
func ExampleManager_RestoreBundle() {
	ctx := context.Background()
	dir, db, err := exampleDB(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()

	m, err := sqlbackup.New()
	if err != nil {
		fmt.Println(err)
		return
	}
	backup := filepath.Join(dir, "copy.db")
	if _, err := m.Create(ctx, db, backup, nil); err != nil {
		fmt.Println(err)
		return
	}
	config := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(config, []byte("name = \"notes\"\n"), 0o600); err != nil {
		fmt.Println(err)
		return
	}
	bundle := filepath.Join(dir, "notes.bundle")
	if _, err := m.Bundle(ctx, backup, bundle, sqlbackup.File{Name: "config.toml", Path: config}); err != nil {
		fmt.Println(err)
		return
	}

	// The application is still running, so this is refused.
	database := filepath.Join(dir, "data", "app.db")
	_, err = m.RestoreBundle(ctx, bundle, filepath.Join(dir, "app.db"))
	fmt.Println("running:", errors.Is(err, sqlbackup.ErrLive))
	if err := db.Close(); err != nil {
		fmt.Println(err)
		return
	}

	res, err := m.RestoreBundle(ctx, bundle, database)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("restored files:", len(res.Files))
	fmt.Println("replaced a database:", res.SafetyCopy != "")
	// Output:
	// running: true
	// restored files: 1
	// replaced a database: false
}

// Back up before migrations run, keeping the last five.
func ExampleManager_BeforeMigrate() {
	ctx := context.Background()
	dir, db, err := exampleDB(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	defer func() { _ = db.Close() }()

	m, err := sqlbackup.New()
	if err != nil {
		fmt.Println(err)
		return
	}
	backups := filepath.Join(dir, "backups")
	migrator, err := sqlmigrate.New(
		[]sqlmigrate.Migration{
			{Version: 1, Name: "notes", SQL: "CREATE TABLE notes (body TEXT)"},
			{Version: 2, Name: "tags", SQL: "CREATE TABLE tags (name TEXT)"},
		},
		sqlmigrate.WithBeforeApply(m.BeforeMigrate(db, backups, sqlbackup.Retention{KeepLast: 5})),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := migrator.Up(ctx, db.Write()); err != nil {
		fmt.Println(err)
		return
	}
	all, err := m.List(ctx, backups)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, b := range all {
		fmt.Println("from", b.Manifest.Metadata["from_version"], "to", b.Manifest.Metadata["to_version"])
	}
	// Output:
	// from 1 to 2
}

// Remove backups older than thirty days, but always keep the last seven.
func ExampleManager_Prune() {
	ctx := context.Background()
	dir, db, err := exampleDB(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	defer func() { _ = db.Close() }()

	// A clock of our own stands in for two months of nightly backups.
	now := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	m, err := sqlbackup.New(sqlbackup.WithClock(func() time.Time { return now }))
	if err != nil {
		fmt.Println(err)
		return
	}
	backups := filepath.Join(dir, "backups")
	for range 60 {
		now = now.Add(24 * time.Hour)
		if _, err := m.CreateIn(ctx, db, backups, "nightly", nil); err != nil {
			fmt.Println(err)
			return
		}
	}
	removed, err := m.Prune(ctx, backups, sqlbackup.Retention{
		Prefix: "nightly", KeepLast: 7, MaxAge: 30 * 24 * time.Hour,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("removed", len(removed))
	// Output:
	// removed 29
}

// exampleDB makes a temporary application database at schema version 1.
func exampleDB(ctx context.Context) (string, *sqlitedb.DB, error) {
	dir, err := os.MkdirTemp("", "sqlbackup-example")
	if err != nil {
		return "", nil, fmt.Errorf("temporary directory: %w", err)
	}
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		return "", nil, fmt.Errorf("open: %w", err)
	}
	migrator, err := sqlmigrate.New([]sqlmigrate.Migration{
		{Version: 1, Name: "notes", SQL: "CREATE TABLE notes (body TEXT)"},
	})
	if err != nil {
		return "", nil, fmt.Errorf("migrations: %w", err)
	}
	if _, err := migrator.Up(ctx, db.Write()); err != nil {
		return "", nil, fmt.Errorf("migrate: %w", err)
	}
	return dir, db, nil
}
