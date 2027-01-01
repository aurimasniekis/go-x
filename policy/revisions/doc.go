// Package revisions keeps immutable, numbered versions of named documents in
// SQLite and says which one is active.
//
// A document is any bytes under a name, such as a rules file or an e-mail
// template. [Store.Append] adds the next version of a name without making it
// active. [Store.Activate] runs a [Validator] over a version and, if it
// passes, makes that version the active one. Rolling back is activating an
// older version. [Store.Prune] deletes old versions but never the active one.
// A follower reads the active version with [Store.Load], which answers
// [ErrUnchanged] while nothing has been activated since its last read.
//
// Writers do not overwrite each other: Append takes the latest number the
// caller has seen and Activate the active number, and both return
// [ErrConflict] when it is no longer true.
//
// Every write has a Tx variant that runs in the caller's transaction, so that
// several names can be activated together, or a change committed with other
// rows. A Tx method can run more than one statement: on any error, roll the
// transaction back.
//
// A [Store] is made by [New]; its zero value is not usable. It is safe for
// concurrent use, and writers that share only the database file, through
// separate handles, conflict in the same way.
// [Install] creates the two tables; [Verify] checks tables made by the
// application's own migrations.
//
// The package does not parse documents, decide who may write them, record
// audit events or tell other processes about a change.
package revisions
