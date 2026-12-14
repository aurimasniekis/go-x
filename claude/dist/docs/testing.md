---
title: Testing with disttest
weight: 30
summary: "Use the fake TLS release host in tests: publish versions, tamper with downloads, stall them, and use a fake clock."
---

Package `disttest` is a fake of the release host served over TLS by `httptest`. Tests that use it make no network
calls.

```go
srv := disttest.New(t)
srv.Add("2.1.100", disttest.StubBinary("2.1.100")) // binary and a matching manifest
srv.SetPointer("stable", "2.1.100")
m := srv.Manager(t, t.TempDir(), dist.WithClock(clk)) // base URL, platform and TLS client are preconfigured
```

- `SetBinary` and `SetManifest` serve tampered bytes, to test that the manager refuses them.
- `Hold` makes binary downloads wait until `Release`, to test concurrency and background installs.
- `BinaryHits` counts binary downloads: assert a cached version was not fetched again.
- `Manager` cleans up, including making the read-only version directories writable so `t.TempDir()` can be removed.
  Without a `*testing.T`, use `Start`, `NewManager` and `MakeWritable`.

Pass a `clock.Fake` with `dist.WithClock` to control pointer memoisation and `Run`'s refresh ticks without sleeping.
A manager that waits for a lock another manager holds also polls on its clock: give both managers the real clock, or
advance the fake one.
