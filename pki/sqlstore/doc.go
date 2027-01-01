// Package sqlstore keeps the state of [ca.Manager] in SQLite, through
// [sqlitedb]: one row per trust domain, holding the domain's document and
// its version.
//
// # Entry points
//
// [Install] creates the table and [New] returns a [Store], which is a
// [ca.Store] (suite: catest). [Store.InTx] returns a ca.Store that reads and
// writes through the caller's transaction; [Store.LoadTx], [Store.SaveTx]
// and [Store.DomainsTx] are the same methods with the [Querier] as an
// argument. The zero Store and the zero TxView are not usable.
//
// # What is stored
//
// The document is stored as the Manager hands it over, byte for byte. The
// private keys in it are sealed by the Manager's ca.Sealer; this package
// never sees a plain key and does not encrypt anything itself. Certificates,
// states and domain names are readable by anyone who can read the file, and
// whoever can write it can change what is trusted.
//
// # Concurrency
//
// A [Store] is safe for concurrent use, and several handles on one database
// file, such as those of several processes, may share the table. A save is one
// statement that only replaces the version the caller read, so a writer with an
// older document gets [ca.ErrConflict] instead of undoing a newer change, such
// as a revocation. A [TxView] belongs to its transaction: do not use it after
// the transaction has ended.
//
// # Versions
//
// A version is the time of its save in Unix milliseconds, or one more than the
// version before if that is higher. A row that is deleted and created again, or
// restored to an older version, therefore gets versions that older writers do
// not hold. This rests on the clock: after it went back, or with a clock that
// stands still, a version can repeat, and a writer with an old document is then
// not refused. Restart the processes after restoring a backup.
//
// # Schema
//
// [Install] creates the table pki_ca_domains (STRICT, in one transaction), or
// copy [Schema] into the service's own migrations and check it with
// [Verify]. [WithTable] sets another name and [SchemaFor] returns the SQL for
// it. Install fails with an error wrapping [sqlitedb.ErrSchemaMismatch] when
// a table of that name exists with other columns. updated_at is INTEGER Unix
// milliseconds.
//
// # Durability
//
// The synchronous level belongs to the database handle. The sqlitedb default,
// NORMAL, can lose the last commits on power loss, and the last commit may be
// a revocation: open the database with
// sqlitedb.WithSynchronous(sqlitedb.SynchronousFull). [New] returns
// [ErrNotDurable] otherwise, unless [WithWeakDurability] is given.
package sqlstore
