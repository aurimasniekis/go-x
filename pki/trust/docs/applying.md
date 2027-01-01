---
title: Applying a plan
weight: 10
summary: Mount or copy the system bundle, set the variables, and change roots safely.
---

A plan has three parts: files, variables and overlays. Use the overlays first,
then the files and variables: programs that use the system store need no
variable, and they keep working when their environment is cleared.

## Read the image

`FromImage` and `SystemOverlays` take the root directory of an image. For a
directory on disk, open it with `os.OpenRoot`, which also guards against links
out of the directory while the tree changes:

```go
root, err := os.OpenRoot(rootfs)
if err != nil {
    return err
}
defer func() { _ = root.Close() }()

public, _, err := trust.FromImage(root.FS())
if errors.Is(err, trust.ErrNoBundle) {
    public, err = trust.ParsePEM(fallbackPEM) // roots you ship and update
}
```

An `fs.FS` of your own, over a layer or an archive, should implement
`fs.ReadLinkFS`. Without it the file system resolves its links itself, and this
module cannot keep them inside the image. Nor can it see them: `SystemOverlays`
then gives no `Anchor`, warns, and a `Path` may be a link.

## Put the files in place

Write the files into a directory of the host and mount the **directory** at
`Input.Dir`. A mounted single file keeps its old content when it is replaced;
a mounted directory shows the new one.

`FromImage` and `SystemOverlays` need a tree that does not change while they
run. The roots read from an image are only for programs of that image.

## Apply the overlays

Each `Overlay` names the system bundle of the image (`Path`), the file of the
plan that replaces it (`File`) and where the system's update command looks for
local CAs (`Anchor`).

`Path` and `Anchor` are paths in an image you do not trust. Copy to them through
`os.Root` or inside the container, never by joining them to a directory of the
host: a link of the image can lead outside it. The image also chooses where its
bundle is, so check `Path` against files you put into the image yourself.

`Anchor` is empty, and `SystemOverlays` warns, when the layout is unknown, when
something other than plain directories and a file is in the way, when the anchor
is one of the system bundles itself, or when the file system has no
`fs.ReadLinkFS`.
Then an update of the system bundle drops the managed CA.

- **Read-only root**: mount `File` over `Path`.
- **Writable root**: before the start, copy `File` to `Path` and `extra.pem` to
  `Anchor`, creating its directory if the image has none. Do not mount over `Path` here: the update command cannot replace a
  mounted file, so installing the `ca-certificates` package would fail. With
  the CA at `Anchor`, the update command keeps it.

The opt-in integration test takes the overlay from an image's own tree, copies
the files and runs the distribution's update command: the managed CA and the
public roots are still there. It has passed with `eclipse-temurin:21-jdk`
(Ubuntu), `eclipse-temurin:21-jdk-alpine`, `buildpack-deps:bookworm-curl`
(Debian) and `fedora:43`.

When `extra.pem` holds two roots, as during a rotation, Debian's
`update-ca-certificates` may warn that the anchor holds more than one
certificate.

## Change roots while programs run

Many programs read their trust once, when they start. New files reach the
programs started after the change, not the running ones. A CA that moves to a
new root should keep running programs working by other means, such as a
certificate that cross-signs the new root with the old one, and drop the old
root only when no program that started before the change runs.

A copied system bundle is not updated by writing the directory again: it gets
new roots at the next start of the container.

## Machines that poll

`Handler` serves the bundle as PEM with an ETag. Use it only for machines that
already have a way to trust that server: over an unverified connection it would
let anybody give them a root.
