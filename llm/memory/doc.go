// Package memory is conflict-free agent memory over any storage backend.
//
// A memory collection is one independent store of notes (Markdown files with
// frontmatter, plus .txt, .json and .yaml files), addressed by a [Scope] such
// as "project/demo/role/planner". Each collection has exactly one line of
// history, kept the way git keeps it but without git:
//
//   - immutable, content-addressed blobs (SHA-256) for file content;
//   - snapshots: sorted lists of path, blob and size;
//   - revisions: snapshot, parent, base, author, reason, time and the merge
//     record;
//   - one mutable head per collection, moved only by compare-and-swap.
//
// # Backends
//
// Storage is two small interfaces, [Blobs] and [Heads] ([BlobLister] is
// optional and enables garbage collection). This package ships [Memory] (for
// tests), [Dir] (a private local directory, file-locked heads), [ObjstoreBlobs]
// (local disk or S3 through the objstore module; pair it with Dir or SQL heads)
// and [SQL] (database/sql with no driver dependency). Package memorytest is the
// conformance suite every backend passes.
//
// # Commits never conflict
//
// [Store.Commit] takes the revision the changes were made from (the base).
// When the head has moved on, the changes are merged onto it file by file:
//
//   - a file only one side changed takes that side;
//   - identical changes are taken once;
//   - both edited: Markdown frontmatter merges key by key (lists as sets; for
//     a scalar both sides set, the commit wins and the old value is recorded),
//     the body merges line by line (diff3);
//   - when edits overlap, the head's version stays and the commit's version
//     is written next to it as a conflict sibling "stem~session.md" with
//     "conflict: <path>" in its frontmatter;
//   - an edit beats a delete, on either side;
//   - two different files created at one path merge like edits of an empty
//     file, so they usually become a sibling.
//
// The result is committed with a compare-and-swap of the head, merging again
// when another writer won the race ([WithRetries]). Commits fail only on
// validation: forbidden paths, size [Limits], non-text content, and secrets
// found by the redact module's scanner ([WithSecretPolicy]). A commit with a
// [Meta.Key] is idempotent.
//
// # Strict mode: stale writes are rejected
//
// Merging is deprecated. With [WithRejectStale], [Store.Commit] works like a
// git push: every change is checked against the version of its file the writer
// saw (the file in the base, or [Change.Base]), and a commit that changes a
// file that has changed since fails as a whole with an error wrapping
// [ErrConflict], a [*ConflictError] carrying the head and every stale path
// with its current version. Nothing is merged, no sibling note is created, and
// nothing is lost: re-read, redo the change and commit again (see
// [Session.ReadHead] and [Session.Resolve]). Creating a file that exists, and
// editing one that was deleted, conflict the same way. Exactly one of any
// number of writers from one base wins, on every backend. A later release will
// make this the only mode.
//
// # Sessions
//
// A [Session] is a working copy: [Store.OpenSession] (or [OpenSession] with a
// remote client) checks out each mounted collection into a folder of plain
// files for an agent to edit, or keeps it in memory for [Session.Read],
// [Session.Write] and [Session.Delete]. [Session.Commit] finds what changed,
// commits it, and brings the folder up to date, including siblings and the
// generated [IndexFile] (MEMORY.md, never stored unless [WithStoredIndex]).
// The session's state lives outside the folder, so a crashed session resumes
// by opening the same ID again.
//
// # History
//
// [Collection] reads history ([Collection.Log], [Collection.Diff],
// [Collection.Read]), restores files ([Collection.Revert]) and lists open
// conflict siblings ([Collection.Conflicts]). [Collection.Maintain] applies a
// [Retention] (by age, by revision count, both, or none) and garbage-collects
// unreferenced content after a grace period, behind a write barrier that
// keeps content a concurrent commit brings back ([BlobLister]).
//
// # Concurrency
//
// [Store], [Collection] and the backends are safe for concurrent use, also
// across processes that share a backend. A [Session] is not; open one session
// per agent.
package memory
