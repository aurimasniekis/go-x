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
module cannot keep them inside the image.

## Put the files in place

Write the files into a directory of the host and mount the **directory** at
`Input.Dir`. A mounted single file keeps its old content when it is replaced;
a mounted directory shows the new one.

## Apply the overlays

Each `Overlay` names the system bundle of the image (`Path`), the file of the
plan that replaces it (`File`) and where the system's update command looks for
local CAs (`Anchor`).

- **Read-only root**: mount `File` over `Path`.
- **Writable root**: before the start, copy `File` to `Path` and `extra.pem` to
  `Anchor`. Do not mount over `Path` here: the update command cannot replace a
  mounted file, so installing the `ca-certificates` package would fail. With
  the CA at `Anchor`, the update command keeps it.

The opt-in integration test runs the copy and the update command in the images
you name; it has passed with `eclipse-temurin:21-jdk` (Ubuntu based) and
`fedora:43`.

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
