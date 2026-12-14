// Package memory is agent memory over any storage backend, where concurrent
// edits to one note behave like git push.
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
// # Stale writes are rejected
//
// [Store.Commit] takes the revision the changes were made from (the base),
// and every change is checked against the version of its file the writer
// saw (the file in the base, or [Change.Base]). It is accepted only when
// none of the files it changes has changed since, like a git push:
//
//   - if the head moved but no changed file did, the changes apply on top of
//     it;
//   - if one did, the whole commit fails with an error wrapping
//     [ErrConflict], a [*ConflictError] carrying the head and every stale
//     path with its current version. Nothing is merged, nothing is written,
//     no sibling note is created, and nothing is lost: re-read, redo the
//     change and commit again;
//   - creating a file that exists, editing one that was deleted and deleting
//     one that changed conflict the same way; a change whose result the head
//     already has is not a conflict.
//
// The check and the compare-and-swap of the head make exactly one of any
// number of writers from one base win, on every backend ([WithRetries]
// bounds the swap retries). Commits otherwise fail on validation: forbidden
// paths, size [Limits], non-text content, and secrets found by the redact
// module's scanner ([WithSecretPolicy]). A commit with a [Meta.Key] is
// idempotent.
//
// # Sessions
//
// A [Session] is a working copy: [Store.OpenSession] (or [OpenSession] with a
// remote client) checks out each mounted collection into a folder of plain
// files for an agent to edit, or keeps it in memory for [Session.Read],
// [Session.Write] and [Session.Delete]. [Session.Commit] finds what changed,
// commits it (or fails with [ErrConflict]; see [Session.ReadHead] and
// [Session.Resolve]), and brings the folder up to date, including the
// generated [IndexFile] (MEMORY.md, never stored unless [WithStoredIndex]).
// The session's state lives outside the folder, so a crashed session resumes
// by opening the same ID again.
//
// # History
//
// [Collection] reads history ([Collection.Log], [Collection.Diff],
// [Collection.Read]), restores files ([Collection.Revert]) and lists conflict
// siblings written by earlier versions ([Collection.Conflicts]). [Collection.Maintain] applies a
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
