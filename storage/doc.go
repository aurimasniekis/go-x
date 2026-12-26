// Package storage reports how much space a service uses, by category, and
// removes what is older than a chosen age, with a preview first: what a
// "storage" settings page needs.
//
// A [Category] has a [Source]. Three are built in:
//
//   - [Table]: the rows of a SQLite table, aged by a time column.
//   - [Files]: the files with a suffix in one directory, aged by
//     modification time, optionally keeping the newest ones.
//   - [Pruned]: a table that only its owner may delete from, such as the
//     tamper-evident log of the auditchain module.
//
// Anything else is a Source of your own. [New] binds the built-in sources to
// a database and a directory; [Storage.List] reports the usage of every
// category, [Storage.Cleanup] previews or removes old data and
// [Storage.CleanupBefore] confirms a preview, removing what it showed.
//
// # Ages
//
// A cleanup removes what is older than a cutoff. An age of zero or less, or
// below the category's MinAge, is refused with [ErrTooRecent], so data newer
// than MinAge cannot be removed. There is no "remove everything" call.
//
// An age cleanup can still remove everything a category holds, such as every
// backup when no new one was made for a while. For files,
// [FileSource.KeepNewest] always keeps the newest ones; it is off by default.
//
// # Bytes are estimates
//
// The byte counts add up content: the stored values of a table's size
// columns, or file sizes. Indexes and page overhead are left out, and SQLite
// reuses the space of deleted rows without shrinking the database file; call
// IncrementalVacuum of the sqlitedb module to return free pages to the file
// system.
//
// Usage reads every row or file, so call it when somebody asks, not on every
// request.
//
// # Zero values and concurrency
//
// The zero [Storage] is not usable; create it with [New]. A Storage is safe
// for concurrent use, provided the custom sources and the Pruner it was given
// are. It has no tables of its own.
package storage
