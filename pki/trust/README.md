# pki/trust

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/pki/trust.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/pki/trust)

Turn public CA roots into the trust files and environment variables that
operating systems and language runtimes read, so that the programs in a
container or on a build machine accept a CA of your own. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/pki/trust@latest
```

## Usage

```go
public, _, err := trust.FromImage(image)   // the roots the image came with
managed, err := trust.ParsePEM(caPEM)      // your CA; a private key is refused
overlays, warnings := trust.SystemOverlays(image)

plan, err := trust.Prepare(trust.Input{
    Full:     public.With(managed),
    Extra:    managed,
    Dir:      "/run/trust",                // as the program will see it
    Env:      env,                         // what the program would get
    Overlays: overlays,
}, trust.Defaults()...)

err = plan.Write(hostDir)                  // mount hostDir at /run/trust
// set plan.Env, apply plan.Overlays, report warnings and plan.Warnings
```

`image` is the root directory of the image as an `fs.FS`. If the image has no
bundle, `FromImage` returns `ErrNoBundle`: supply the public roots yourself,
since none are built in. The roots it returns are what that image says: use them
only for programs of that image, never for another one and never to check
servers yourself.

## What it writes

| File | Holds |
| ---- | ----- |
| `full.pem` | public roots and your CA, for settings that replace the defaults |
| `extra.pem` | your CA only, for settings that add to them |
| `trust.p12` | public roots and your CA as a Java trust store without a password |

| Adapter | Sets | Against the program's own roots | File |
| ------- | ---- | ------------------------------- | ---- |
| `system` | no variable: the overlays of the system bundle | replaces | `full.pem` |
| `openssl` | `SSL_CERT_FILE` | replaces the default file | `full.pem` |
| `curl` | `CURL_CA_BUNDLE` | replaces | `full.pem` |
| `git` | `GIT_SSL_CAINFO` | replaces | `full.pem` |
| `node` (and npm) | `NODE_EXTRA_CA_CERTS` | adds | `extra.pem` |
| `python` | `REQUESTS_CA_BUNDLE`, `PIP_CERT` | replaces | `full.pem` |
| `uv` | `SSL_CERT_FILE` | replaces | `full.pem` |
| `deno` | `DENO_CERT` | adds | `extra.pem` |
| `cargo` | `CARGO_HTTP_CAINFO` | replaces | `full.pem` |
| `aws` | `AWS_CA_BUNDLE` | replaces | `full.pem` |
| `java` | appends `-Djavax.net.ssl.trustStore` to `JAVA_TOOL_OPTIONS` | replaces | `trust.p12` |

`Variables(name, roots, names...)` makes such an adapter for another program.

Only the Java trust store and the update of a copied system bundle are tested
against real programs, in the opt-in integration tests (Java with Temurin 21).
The tests of the variables check which variable and file the module produces,
not that the tool reads it or whether it replaces or adds.

## Rules

- A variable the user set, even to an empty value, is not overwritten;
  `Plan.Warnings` names it. `JAVA_TOOL_OPTIONS` is appended to, unless it
  already names a trust store.
- No variable that turns verification off is set, and `Prepare` refuses an
  adapter of yours that sets a known one (`ErrForbiddenVariable`). A known one
  in the user's environment is named in `Plan.Warnings`. It knows names only: it
  cannot see an option inside a value.
- `Plan.Warnings` says if `Full` holds nothing beyond `Extra`, so that the
  public roots are missing.
- A Java option of the user's that names a trust store or its type is left
  alone, and that JVM is not covered.
- A certificate that is given twice is kept once. Expired certificates are
  kept; `Bundle.Expired` lists them.
- A private key in the input is refused (`ErrPrivateKey`). The check is for PEM
  keys.
- Only CA certificates are accepted: a server certificate, or one without basic
  constraints, is refused.
- `FromImage` leaves out certificates that crypto/x509 cannot read or that are
  not CA certificates, and counts them (`Bundle.Skipped`, reported by
  `Prepare`). `New` and `ParsePEM` refuse them.
- `FromImage` and `SystemOverlays` need a tree that does not change while they
  read it.
- The `Path` and `Anchor` of an overlay are paths in an image you do not trust.
  Copy to them through `os.Root` or inside the container.
- An overlay has no `Anchor`, with a warning, if the layout is unknown, the
  anchor's path is not plain or is a system bundle itself, or the `fs.FS` has no
  `fs.ReadLinkFS` (`os.DirFS` and `os.Root.FS` have it). An update of the system
  bundle then drops your CA.
- `Plan.Write` replaces each file atomically, not the set of files as a whole.
  It does not change the mode of a directory that exists, and refuses one that
  others cannot read.

## What cannot be made to work

These programs do not take their trust from these files or variables. The
module has no setting that makes them accept your CA by skipping verification.

| Case | What happens | Way out |
| ---- | ------------ | ------- |
| Pinned certificate or key | the client refuses | let that destination through without interception, and send it no credentials |
| Roots compiled into the program (Rust with webpki-roots, some Go programs with their own pool) | the client refuses | such an exception |
| Java programs with their own trust store or `SSLContext` | the client refuses | the program's own setting, or an exception |
| Chromium, Firefox, Electron | not checked; they have their own stores | check before you rely on them |
| Mutual TLS to the upstream | the client certificate ends at whatever intercepts | an exception |
| Programs started with a cleared environment (sudo, cron, some test runners) | the variables are gone | programs that read the system bundle still work; those that do not by default (Java, Node.js, requests, Deno) are not covered |
| A container inside the container | it has its own files | not supported |

## Guides

- [Applying a plan](docs/applying.md): mounting or copying the system bundle,
  images without one, and changing roots while programs run.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
