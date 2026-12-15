// Package sqlkeystore keeps the keys of a [keyring.Keyring] in SQLite and
// re-encrypts sealed columns after a key rotation.
//
// # Key store
//
// [Store] implements [keyring.KeyStore] over a [sqlitedb.DB]. Create its
// two STRICT tables with [Install] (or put [Schema] in a migration and
// check it with [Verify]), then pass [New] to [keyring.Load]. Times are Unix
// milliseconds. [Tables], [SchemaFor] and [WithTables] use other table names.
// Install fails with [ErrSchemaMismatch] on a table of the same name with
// other columns, for example a v0.1 database; the docs give the migration:
//
//	db, _ := sqlitedb.Open(ctx, path)
//	_ = sqlkeystore.Install(ctx, db)
//	kr, _ := keyring.Load(ctx, sqlkeystore.New(db), wrapper, purposes)
//
// Every write is one SQLite transaction, so concurrent processes that start
// on an empty database create each key once: the loser gets
// [keyring.ErrConflict] and the keyring reloads. The store passes the
// [keyringtest.Run] suite. A Store is safe for concurrent use.
//
// # Resealing columns
//
// After [keyring.Keyring.Rotate], values sealed under older versions still
// need the old keys. [ResealColumns] re-encrypts them in batches under the
// active version, each row with a compare-and-swap so that a concurrent
// update is never overwritten, and its [Report] says which key versions
// are still in use. [VersionsInUse] answers that question alone. Call
// ResealColumns repeatedly until [Report.Done], then retire the old
// versions. Columns are described by [Column]; identifiers are validated
// and quoted, never concatenated unchecked.
//
// This module is not byte-compatible with go-spaceman's key table; see the
// migration guide in the docs.
package sqlkeystore
