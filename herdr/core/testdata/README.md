# Test data

`released.openrpc.json` and `hc.openrpc.json` are unmodified copies of
`schema/released.openrpc.json` and `schema/hc.openrpc.json` from
[herdr-core](https://github.com/herdrdev/herdr-core) at commit `fd5e917f`
(version 0.1.23). They are the OpenRPC description of herdr-core's API:
`released.openrpc.json` is the API as last released, `hc.openrpc.json`
adds the unreleased methods and fields that this module ships as
Experimental.

herdr-core is licensed under the Apache License, Version 2.0
(<https://www.apache.org/licenses/LICENSE-2.0>); the copies keep their
`info.license` field. They are used only by the schema conformance test
(`schema_internal_test.go`), which checks this package's types against
them. To move to a newer herdr-core release, replace both files with that
release's copies, update the commit and version above and
`SchemaVersion`, and fix what the test reports.
