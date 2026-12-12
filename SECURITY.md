# Security policy

## Supported versions

Security fixes are released for the latest minor version of each module.
Before `v1.0.0`, upgrade to the latest release to receive fixes; from `v1`
on, fixes go to the latest minor release of the current major version.

Modules support the latest stable Go release. Keep your Go toolchain up to
date as well: many vulnerabilities are fixed in the standard library.

## Reporting a vulnerability

Do not open a public issue. Report it privately through GitHub:

1. Open the [Security tab](https://github.com/aurimasniekis/go-x/security)
   of this repository.
2. Choose **Report a vulnerability** and fill in the form.

Include the module and version, a description of the problem and its
impact, and a minimal reproduction if you have one.

You will get an acknowledgement within 7 days. Once the issue is confirmed,
a fix is released and a GitHub security advisory is published, crediting
you unless you prefer otherwise. Vulnerabilities in published versions are
also reported to the [Go vulnerability database](https://pkg.go.dev/vuln/)
so `govulncheck` users are warned.

## Automated checks

Every pull request and a weekly scheduled job run
[govulncheck](https://go.dev/doc/security/vuln/) on every module. CodeQL,
dependency review and OpenSSF Scorecard also run in CI.
