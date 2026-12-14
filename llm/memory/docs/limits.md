---
title: Limits and validation
weight: 40
summary: "What a commit refuses: size limits and their defaults, path rules and forbidden paths, allowed extensions, text-only content and the secret scan."
---

Validation is the only way a commit fails. Paths, content, the per-note and
per-commit sizes and the secret scan are checked before anything is
written. The collection-wide limits (`Files`, `CollectionBytes`) can only
be checked on the merged result, after the commit's new content is stored;
a commit refused there leaves that content unreferenced, and
[garbage collection](history.md) removes it. Error messages name the path,
line or total, and never include note content or secrets.

## Size limits

Set them with `WithLimits(memory.Limits{...})`. A zero field keeps its
default, and a negative field disables that limit. Going over a limit fails
with `ErrTooLarge`.

| Limit | Field | Default |
| --- | --- | --- |
| One file | `NoteBytes` | 1 MiB |
| New content in one commit | `CommitBytes` | 16 MiB |
| All files of a collection, after the commit | `CollectionBytes` | 64 MiB |
| Files in a collection | `Files` | 5,000 |
| Directory depth of a file | `Depth` | 4 |
| Diff work of one commit's line merges | `MergeSteps` | 16,777,216 steps |

The collection-wide limits only refuse commits that grow a collection past
them: a commit that keeps or lowers the file count or the total size always
goes through, so a collection over a lowered limit can still be cleaned up
by deleting.

Sessions also refuse files over `SessionSpec.MaxFileBytes` while scanning
their folder. It defaults to the store's `NoteBytes`.

`MergeSteps` is shared by every line merge of a commit, retries included.
A file whose versions are so different that merging them would take more
than is left is kept as a [conflict sibling](merging.md) instead; a
negative value removes the bound.

## Paths

A path must be:

- clean and relative, valid UTF-8, at most 1024 bytes, with segments of at
  most 255 bytes;
- free of backslashes, control characters, and Unicode combining or format
  characters. Without Unicode normalization in the standard library, these
  are refused to remove the most common way of spelling one name two ways.
  This is not complete: singleton equivalents (U+212B ANGSTROM SIGN and
  U+00C5), Hangul jamo and precomposed syllables, and names that differ only
  in case on a case-insensitive session filesystem still pass;
- not hidden: no segment may start with `.`;
- not version-control data or harness configuration: `.git*`, `.claude`,
  `.codex`, `.agents`, `.mcp.json`;
- not below `.memory/` (collection configuration) unless `Meta.Policy` is
  set;
- not matching a `WithForbidden` pattern (`path.Match` syntax; a pattern
  ending in `/` covers everything below);
- not a new conflict-sibling name (`stem~name.ext`);
- of an allowed extension: `.md`, `.txt`, `.json`, `.yaml` or `.yml` by
  default. `WithExtensions(...)` changes the list, and `WithExtensions()`
  with no arguments allows any extension.

These fail with `ErrForbiddenPath`. Changes to `MEMORY.md` are not errors:
they are ignored and reported in `Result.Notes`.

## Content

Content must be UTF-8 text without NUL bytes (`ErrInvalidContent`). Binaries
do not belong in memory.

## Secrets

Every change's content and path, and the commit's `Meta` strings (`Key`,
`Session`, `Author`, `Reason`), are scanned with the redact module's
`Redactor.Text`. That covers its default token prefixes and patterns (API
keys, private keys, ...) and any secret registered with `Redactor.Add`.
Pass your own scanner with `WithRedactor`. What happens on a match is set
with `WithSecretPolicy`:

| Policy | Content and `Meta` | Paths |
| --- | --- | --- |
| `SecretReject` (default) | The commit fails with `ErrSecret`, naming the path and line (or the `Meta` field), never the value | refused |
| `SecretMask` | The secret is replaced by the redactor's mask and the commit goes on | refused (a path cannot be masked) |
| `SecretAllow` | No scan | no scan |

A refused path is named by its position in the commit, never by the path
itself.

Treat blobs in an object store or database as being as sensitive as the
transcripts the notes came from. Encrypt the bucket or database at rest.
