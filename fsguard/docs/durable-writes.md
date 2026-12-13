---
title: Durable writes
weight: 20
summary: "WriteFileSync replaces a file atomically and survives a crash; FsyncDir makes other renames and creations durable."
---

`os.WriteFile` followed by a crash can leave a truncated or empty file, and
a rename is not durable until the directory itself is synced.

## Replace a file

```go
err := fsguard.WriteFileSync(path, data, 0o600)
```

It writes a temporary file next to `path`, applies `perm` exactly (no umask),
syncs it, renames it over `path` and syncs the directory. After a crash
`path` holds the old or the new content. A failure removes the temporary
file and leaves `path` as it was. The directory must exist; create it with
`PrepareDir`.

## Other operations

For files you create or rename yourself, sync the file, then the directory:

```go
f.Sync()
os.Rename(tmp, final)
err := fsguard.FsyncDir(filepath.Dir(final))
```

`FsyncDir` returns an error on platforms that cannot sync directories.
