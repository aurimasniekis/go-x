// Package revisions keeps immutable, numbered versions of named documents in
// SQLite and says which one is active.
//
// A document is any bytes under a name, such as a rules file or an e-mail
// template. [Store.Append] adds the next version of a name without making it
// active. [Store.Activate] runs a [Validator] over a version and, if it
// passes, makes that version the active one. Rolling back is activating an
// older version. [Store.Prune] deletes old versions but never the active one.
// A follower reads the active version with [Store.Load], which answers
// [ErrUnchanged] while the sequence and digest it holds are still the active
// ones.
//
// Other processes follow over HTTP: [Handler] serves active revisions, with
// long polling, and a [Client] loads them and refuses to go back to an older
// one. Followers report what they serve, [Store.Report], and [Store.Converged]
// says who has applied a sequence; [Convergence.Done] says whether every known
// follower did, and [Convergence.Expired] whether the others have gone quiet
// for long enough. Reports need the table of
// [FollowersSchema], installed by [InstallFollowers].
//
// A [Live] does a follower's work for one document: it keeps the active
// revision compiled and fresh in a policy/live value, tells a [Target] such as
// a gateway about each new one, and only then reports it as applied. Its
// [Source] is the [Store] in the process that has the database and a [Client]
// in every other one, so that each of them reports. (A Live is the running
// side; a [Follower] is what it reports.)
//
// Writers do not overwrite each other: Append takes the latest number the
// caller has seen and Activate the active number, and both return
// [ErrConflict] when it is no longer true.
//
// Every write has a Tx variant that runs in the caller's transaction, so that
// several names can be activated together, or a change committed with other
// rows. A Tx method can run more than one statement: on any error, roll the
// transaction back.
// A *sql.Conn given to one must be inside a transaction.
//
// Versions are immutable to this package only. Anyone who can write the
// database can activate anything without a Validator. The digest finds
// accidental damage to content, not changes to the head, author or note, so a
// program that loads a document should check it again.
//
// A [Store] is made by [New] and a [Client] by [NewClient]; their zero values
// are not usable. Both are safe for concurrent use, and writers that share only the database file, through
// separate handles, conflict in the same way.
// [Install] creates the two tables of versions; [Verify] checks tables made by
// the application's own migrations.
//
// The package does not parse documents, decide who may write them, authenticate
// followers (the [Authorize] of the application does) or record audit events.
// Nothing is pushed: a follower learns of a change when it asks.
package revisions
