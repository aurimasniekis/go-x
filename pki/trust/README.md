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
// set plan.Env, apply plan.Overlays, report plan.Warnings
```

`image` is the root directory of the image as an `fs.FS`. If the image has no
bundle, `FromImage` returns `ErrNoBundle`: supply the public roots yourself,
since none are built in.

## What it writes

| File | Holds |
| ---- | ----- |
| `full.pem` | public roots and your CA, for settings that replace the defaults |
| `extra.pem` | your CA only, for settings that add to them |
| `trust.p12` | public roots and your CA as a Java trust store without a password |

| Adapter | Sets | File |
| ------- | ---- | ---- |
| `system` | no variable: the overlays of the system bundle | `full.pem` |
| `openssl` | `SSL_CERT_FILE` | `full.pem` |
| `curl` | `CURL_CA_BUNDLE` | `full.pem` |
| `git` | `GIT_SSL_CAINFO` | `full.pem` |
| `node` (and npm) | `NODE_EXTRA_CA_CERTS` | `extra.pem` |
| `python` | `REQUESTS_CA_BUNDLE`, `PIP_CERT` | `full.pem` |
| `uv` | `SSL_CERT_FILE` | `full.pem` |
| `deno` | `DENO_CERT` | `full.pem` |
| `cargo` | `CARGO_HTTP_CAINFO` | `full.pem` |
| `aws` | `AWS_CA_BUNDLE` | `full.pem` |
| `java` | appends `-Djavax.net.ssl.trustStore` to `JAVA_TOOL_OPTIONS` | `trust.p12` |

Only the Java trust store is tested against the real program (keytool and a
JVM of Temurin 21, in the opt-in integration test). The tests of the other rows
check which variable and file the module produces, not that the tool reads it.

## Rules

- A variable the user set, even to an empty value, is not overwritten;
  `Plan.Warnings` names it. `JAVA_TOOL_OPTIONS` is appended to, unless it
  already names a trust store.
- No variable that turns verification off is set, and `Prepare` refuses an
  adapter of yours that sets a known one (`ErrForbiddenVariable`). It knows
  names only: it cannot see an option inside a value.
- A certificate that is given twice is kept once. Expired certificates are
  kept; `Bundle.Expired` lists them.
- A private key in the input is refused (`ErrPrivateKey`). The check is for PEM
  keys.
- The module does not check that a certificate is a CA certificate.
- `FromImage` leaves out certificates that crypto/x509 cannot read and counts
  them (`Bundle.Skipped`, reported by `Prepare`). `ParsePEM` refuses them.
- `Plan.Write` replaces each file atomically, not the set of files as a whole.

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
| Programs started with a cleared environment (sudo, cron, some test runners) | the variables are gone | the system bundle still works |
| A container inside the container | it has its own files | not supported |

## Guides

- [Applying a plan](docs/applying.md): mounting or copying the system bundle,
  images without one, and changing roots while programs run.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
