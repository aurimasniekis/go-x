---
title: Files on the target
weight: 40
summary: "Create temporary directories, write files and whole trees atomically with exact modes, read, resolve and remove paths, and find executables, on any target."
---

A Host's file methods work on the target's file system: the local disk, the
server's over SSH, the container's. They exist so that a program can be
given its configuration, credentials and input files, and its results
collected, without a shared volume or `scp`.

| Method | Does | Notes |
| ------ | ---- | ----- |
| `MkdirTemp(ctx, dir, pattern)` | creates a new directory, mode 0700 | `dir` "" is the target's temporary directory |
| `MkdirAll(ctx, p, perm)` | creates `p` and its parents | existing directories are left alone |
| `WriteFile(ctx, name, data, perm)` | replaces a file atomically | the parent must exist |
| `WriteFS(ctx, dir, fsys)` | copies an `fs.FS` into a new directory atomically | `dir` must not exist |
| `ReadFile(ctx, name)` | returns a file's content | |
| `Remove(ctx, name)` | removes a file, symbolic link or empty directory | missing is not an error |
| `RemoveAll(ctx, p)` | removes a tree | missing is not an error; refuses `/` |
| `RealPath(ctx, p)` | resolves every symbolic link | `p` must exist |
| `LookPath(ctx, file)` | finds an executable in the target's `PATH` | |

## Rules that apply to all of them

- **Absolute paths.** Every path is an absolute path on the target. A
  relative path, or one containing a NUL byte, returns a `*fs.PathError`
  wrapping `fs.ErrInvalid` before anything runs. Paths are cleaned
  (`path.Clean`) first.
- **Exact modes.** The mode you pass is the mode the file gets; the
  target's umask does not reduce it. `WriteFile(ctx, p, data, 0o664)`
  produces `-rw-rw-r--` even under umask 022.
- **Errors you can branch on.** Failures wrap a `*fs.PathError` whose
  `Op` names the operation and `Path` the path. Use `errors.Is` with
  `fs.ErrNotExist`, `fs.ErrExist`, `fs.ErrInvalid`, `fs.ErrPermission`,
  `syscall.ENOTDIR` (a path component is not a directory) or
  `syscall.EISDIR` (a directory where a file is needed). Locally these are
  the `os` package's errors. On remote targets the scripts report the
  first four conditions by exit code, and a tool that fails with
  `Permission denied` or `Operation not permitted` (run in the C locale,
  so the message is never translated) gives `syscall.EACCES` or
  `syscall.EPERM`, which match `fs.ErrPermission`. Any other remote
  failure carries the last line of the failing tool's standard error and
  the tool's `*ExitError`; an unreachable target, a `*TransportError`.
  After `Close` every method returns an error wrapping `ErrClosed`.
- **Permission checks by the shell.** Remotely, the scripts test whether
  a path exists before using it. Below a directory the user cannot
  search, that test fails, so `ReadFile` and `RealPath` return
  `fs.ErrNotExist` there, where the local machine returns
  `fs.ErrPermission`.
- **One round trip each.** On SSH and container targets each call runs one
  small POSIX shell script, over the shared connection for SSH. Batch work
  into `WriteFS` rather than many `WriteFile` calls when latency matters.

## Ownership and permissions

Files belong to the user that writes them, and that user's permissions
decide what succeeds:

- Locally, this process's user.
- Over SSH, the login user (`WithUser`, the destination, or the ssh
  configuration).
- In a container, the exec user: `WithUser` if given, else the
  container's default user, often root. Use `WithUser` with the user the
  program will run as, so it can read and change its own files:

```go
box, err := hostexec.Docker("app", hostexec.WithUser("1000:1000"))
```

There is no chown. If a file must belong to another user, write it as
that user, through a Host created with `WithUser`.

## Temporary working directories

The usual shape of a job: make a private directory, put the inputs in,
run the program there, read the result, remove the directory.

```go
dir, err := h.MkdirTemp(ctx, "", "job-")
if err != nil {
    return err
}
defer func() { _ = h.RemoveAll(context.WithoutCancel(ctx), dir) }()

if err := h.WriteFile(ctx, dir+"/input.json", input, 0o600); err != nil {
    return err
}
cmd := h.Command("process", "--in", "input.json", "--out", "result.json")
cmd.Dir = dir
if err := cmd.Run(ctx); err != nil {
    return err
}
result, err := h.ReadFile(ctx, dir+"/result.json")
```

Use `path.Join` or string concatenation for target paths, not
`filepath.Join`: the target is always a Unix system, whatever this
machine is.

`MkdirTemp` creates the directory with mode 0700, so other users of the
target cannot look inside. An empty `dir` means the target's temporary
directory: `$TMPDIR` or `/tmp` on remote targets, `os.TempDir()` of this
process locally. Over SSH and in containers `$TMPDIR` is read in the
environment programs get, so `WithEnv("TMPDIR=/scratch")` moves it there.
The name is `pattern` with a random string appended, or put in place of the
last `*`.

The cleanup above uses `context.WithoutCancel` so that it still runs when
the job's context has been canceled.

## Writing files atomically

`WriteFile` writes a temporary file next to `name` and renames it over
`name`. A program reading the file sees the old content or the new, never
a partial write, which matters for configuration that a running program
reloads. It is atomic, not durable: nothing is fsynced, so a power loss
right after can lose the new content. The parent directory must exist
(`fs.ErrNotExist` otherwise; create it with `MkdirAll`), and `name` must not
be a directory (`syscall.EISDIR`).

`MkdirAll(ctx, p, perm)` gives new directories mode `perm`. Parents it
creates also get owner write and search permission, so that the rest of
the path can be created even with a restrictive `perm`. A non-directory
in the way returns `syscall.ENOTDIR`.

## Writing a tree: WriteFS

`WriteFS(ctx, dir, fsys)` copies any `fs.FS` (an `embed.FS`, an
`os.DirFS`, a `fstest.MapFS` built in memory) into a new directory. It
assembles the tree in a private sibling directory and renames it into
place, so the directory appears complete or not at all:

```go
//go:embed skeleton
var skeleton embed.FS

sub, err := fs.Sub(skeleton, "skeleton")
if err != nil {
    return err
}
if err := h.WriteFS(ctx, "/srv/sites/new-site", sub); err != nil {
    return err
}
```

For generated configuration with secrets, build the tree in memory and set
each mode:

```go
err := h.WriteFS(ctx, dir+"/config", fstest.MapFS{
    "settings.json":     {Data: settings, Mode: 0o644},
    ".credentials.json": {Data: creds, Mode: 0o600},
})
```

Modes follow these rules:

- Files keep their permission bits. A file with none (a `MapFS` entry
  without `Mode`) gets 0600.
- Directories keep their bits if those include owner read, write and
  search; otherwise they get 0700. The same rule applies to the new
  directory itself.
- Anything other than regular files and directories (symbolic links,
  devices) fails with `fs.ErrInvalid` before anything is written.

`WriteFS` never merges: an existing `dir` is `fs.ErrExist`. To replace a
tree, write it under a new name and swap, or remove the old one first.
The parent of `dir` must exist. Over SSH and in containers the tree
travels as a tar stream and the target needs `tar`; ownership is the
writing user's, not taken from `fsys`.

## Reading and finding

`ReadFile` returns a file's whole content: `fs.ErrNotExist` if it is
missing, `syscall.EISDIR` for a directory. For large files, stream them
with a command instead (`h.Command("cat", name)` and `StdoutPipe`).

`RealPath` resolves symbolic links and returns an absolute path. Compare
paths after resolving both: on macOS `/tmp` is `/private/tmp`.

`LookPath(ctx, file)` searches the target's `PATH` as the Host's programs
see it, including `WithEnv`, and returns `ErrNotFound` when nothing
matches. A `file` containing a slash is checked as is. Non-interactive SSH
sessions often have a short `PATH`, so check for tools you rely on before a
long job, and fall back to known locations:

```go
claude, err := h.LookPath(ctx, "claude")
if errors.Is(err, hostexec.ErrNotFound) {
    claude, err = h.LookPath(ctx, "/opt/tools/bin/claude")
}
if err != nil {
    return err
}
```

## Removing

`Remove` removes a file, a symbolic link (not its target) or an empty
directory; `RemoveAll` removes a whole tree. Both treat a missing path as
success, so they are safe in cleanup code. `RemoveAll` refuses `/` with
`fs.ErrInvalid`; any other path is removed as asked, so build the path from
values you control.

See the [WriteFile and WriteFS examples](examples.md) for runnable code,
and [Errors and troubleshooting](errors.md) for transport failures during
file operations.
