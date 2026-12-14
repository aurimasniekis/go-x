package sqlkeystore

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Schema is the SQL that creates the key store's tables. It is idempotent
// (every statement is IF NOT EXISTS) and holds several statements separated
// by semicolons: run it with [Install], or put it in a migration. The table
// names are fixed.
//
// keyring_keys has one row per key: purpose and version (the primary key),
// wrapper_id, wrapped (NULL once the key is retired), created_at and
// retired_at (NULL while in use). keyring_canary has at most one row (id is
// always 1). Every time is an INTEGER of Unix microseconds in UTC.
const Schema = `CREATE TABLE IF NOT EXISTS keyring_keys (
    purpose    TEXT    NOT NULL,
    version    INTEGER NOT NULL CHECK (version > 0),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB,
    created_at INTEGER NOT NULL,
    retired_at INTEGER,
    PRIMARY KEY (purpose, version)
);
CREATE TABLE IF NOT EXISTS keyring_canary (
    id         INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    wrapper_id TEXT    NOT NULL,
    wrapped    BLOB    NOT NULL
);
`

// Install creates the key store's tables in db by running [Schema]. It is
// safe to call on every start. It returns the database's error, wrapped.
func Install(ctx context.Context, db *sqlitedb.DB) error {
	if db == nil {
		return fmt.Errorf("sqlkeystore: install: nil database: %w", ErrInvalidOption)
	}
	if _, err := db.Write().ExecContext(ctx, Schema); err != nil {
		return fmt.Errorf("sqlkeystore: install schema: %w", err)
	}
	return nil
}
