---
title: Limits and validation
weight: 40
summary: "What a commit refuses: size limits and their defaults, path rules and forbidden paths, allowed extensions, text-only content and the secret scan."
---

Validation is the only way a commit fails. Everything here happens before
anything is written. Error messages name the path, line or total, and never
include note content.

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

Sessions also refuse files over `SessionSpec.MaxFileBytes` while scanning
their folder. It defaults to the store's `NoteBytes`.

## Paths

A path must be:

- clean and relative, valid UTF-8, at most 1024 bytes, with segments of at
  most 255 bytes;
- free of backslashes, control characters, and Unicode combining or format
  characters. Without Unicode normalization in the standard library, these
  are refused so that one name cannot be spelled two ways;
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

Every change is scanned with the redact module's `Redactor.Text`. That
covers its default token prefixes and patterns (API keys, private keys, ...)
and any secret registered with `Redactor.Add`. Pass your own scanner with
`WithRedactor`. What happens on a match is set with `WithSecretPolicy`:

| Policy | Effect |
| --- | --- |
| `SecretReject` (default) | The commit fails with `ErrSecret`, naming the path and line, never the value |
| `SecretMask` | The secret is replaced by the redactor's mask and the commit goes on |
| `SecretAllow` | No scan |

Treat blobs in an object store or database as being as sensitive as the
transcripts the notes came from. Encrypt the bucket or database at rest.
