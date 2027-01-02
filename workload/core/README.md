# workload/core

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/workload/core.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/workload/core)

The simple entry point of isolated workloads: an image and what it may do go
in, a running container comes out that reaches one gateway and nothing else.
The package name is `workload`.

A `Runner` puts together an
[isolation.Platform](../isolation/README.md) such as
[workload/docker](../docker/README.md), the
[helper binary](../bootstrap/README.md), and your `Access`, which registers
the workload with your identity store, policies and CA. Closing a workload
revokes that registration first and then removes everything.

## Install

```sh
go get github.com/aurimasniekis/go-x/workload/core@latest
```

## Usage

```go
platform, err := docker.New(engine, gateway, binaries) // workload/docker, bootstrap.FromFS
if err != nil {
  return err
}
runner, err := workload.New(platform, binaries, access, // access is yours
  // What a Docker Engine cannot show, waived once for every workload.
  workload.WithProfile(isolation.Profile{Waive: map[isolation.Guarantee]string{
    isolation.NoHost: "rp_filter is set on the hosts of our engines",
  }}),
)
if err != nil {
  return err
}
w, err := runner.Start(ctx, workload.Spec{Image: "curlimages/curl", Command: []string{"curl", "https://example.com"}})
if err != nil {
  return err // *isolation.RefusedError says what could not be shown
}
defer func() { // revokes, then removes
  if err := w.Close(context.Background()); err != nil {
    log.Print(err) // ErrRevoke: the grant may still work
  }
}()
code, err := w.Wait(ctx)
```

The program in the container needs no proxy settings and no changes: its names
resolve to a relay beside it, and it is given variables that make it trust the
gateway's CA.

An image name alone is the strictest form. Without the waiver, Docker refuses
it, because `network.no_host` cannot be shown there.

## Guides

- [Writing an Access](docs/access.md): connect your identity store, CA and
  gateway, and the mistakes to avoid.
- [Running workloads](docs/running.md): the order of a start, ending,
  revocation, leftovers, errors.

## Limits

- **As isolated as the platform shows, and no more.** This module checks no
  network itself. What was checked is in `Workload.Report`.
- **The gateway decides.** `Policies`, `TLS`, tenant and labels go to your
  `Access`; nothing here enforces them.
- **A workload is not told** that it was revoked. Its connections fail.
- **A revocation can fail.** After `ErrRevoke` the token works until it
  expires, and for ever when `Grant.Expires` is zero.
- **The image's own CA file is not changed.** A program that reads only that
  file, and none of the trust variables, cannot connect through an inspecting
  gateway; see [what the workload gets](docs/running.md).
- **No network is not available**: `NoNetwork` is refused.
- **Leftovers of a crash** stay until `Sweep`, and their grants until they
  expire.
- Tried against a real engine only with `workload/docker`, in the integration
  suite of this module (Linux, amd64). The other tests use the in-memory fake
  of `isolationtest`, which isolates nothing.

## Stability

This module is experimental and pre-1.0: minor releases may change the API,
and every change is listed in the [changelog](CHANGELOG.md).
