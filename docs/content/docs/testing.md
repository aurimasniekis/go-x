---
title: Testing guide
weight: 3
summary: "Test commands, test style, what to test, determinism rules and the 80% patch coverage gate."
---

## Commands

```sh
make test                    # every module, -race, workspace mode (go.work)
make test MODE=isolated      # GOWORK=off: against published dependencies
make test MODULE=ulid        # one module
make cover                   # coverage profiles in coverage/<module>.out
make patchcov BASE=origin/main  # coverage of the lines you changed
make fuzz MODULE=ulid FUZZTIME=30s
make bench MODULE=ulid
```

CI runs every module twice. **Workspace mode** uses a generated `go.work`, so
all modules are tested together at HEAD. **Isolated mode** sets `GOWORK=off`,
so each module builds against the versions its `go.mod` requires, which is
what consumers get. Both must pass.

## Which modules a pull request checks

The CI plan (`gox changed`) selects the modules and examples whose files
changed and everything that depends on them. It selects everything when
shared configuration changed: `scripts/`, `Makefile`, `.golangci.yml`,
`.github/workflows/ci.yml` or `.github/actions/`.

`modules.json` is compared entry by entry between the merge base and the
pull request. Added entries select their modules and edited entries select
theirs with their dependents, so a pull request that adds a module runs that
module's jobs only. Everything is selected when a module was removed, renamed
or reordered, when a top-level field such as `go` changed, or when either
version of the file cannot be read.

The selection covers the per-module jobs (build, vet, test, lint,
vulnerability scan, coverage and API diff). The structure, generated-file,
formatting, `scripts/`, Markdown, YAML and docs site checks always run. A push
to `main` does not narrow a `modules.json` change
(`gox changed --manifest-shared`): it checks everything.

## Style

- **Table-driven tests** with named cases and `t.Run`.
- **`t.Parallel()`** in every test and subtest that can run in parallel. The
  `paralleltest` linter asks for it; a test that cannot run in parallel (for
  example because it uses `t.Setenv`) says why in a `//nolint` comment.
- **Helpers** call `t.Helper()` and take `t` (or `tb testing.TB`) first.
- **Built-in setup:** `t.Context()`, `t.TempDir()`, `t.Setenv()` and
  `b.Loop()` instead of hand-rolled equivalents.
- **Black-box first:** tests live in package `<pkg>_test` and use only the
  exported API. A white-box test (`package <pkg>`, file `*_internal_test.go`)
  is fine when it checks an internal invariant directly.
- **Assertions:** use the standard `testing` package. Compare structures
  with `github.com/google/go-cmp/cmp` in feature modules. Any other test
  library needs a justification in the pull request.

## What to test

- **Examples:** runnable `Example` functions for the main entry points, with
  `// Output:` comments so they run as tests.
- **Fuzz tests** for parsers and anything that handles untrusted input. Seed
  them with the interesting cases from the table tests and check
  round-trip properties.
- **Benchmarks** for hot paths, reporting allocations (`-benchmem`).
- **Concurrency:** types documented as safe for concurrent use get a test
  that hammers them from many goroutines under `-race`.

## Determinism

- **No network** in unit tests. Use `httptest`, fakes or in-memory
  implementations.
- **No sleeps for synchronisation.** Wait on channels, `sync.WaitGroup` or
  `testing/synctest`.
- **No wall-clock dependence.** Inject a clock (an option such as
  `WithClock(func() time.Time)`) and randomness (`WithEntropy`) where the
  output depends on them.
- **Integration tests** that need external services go behind a build tag
  (`//go:build integration`) and read their configuration from the
  environment. `ci` does not run them; the
  [integration workflow](#integration-tests-in-ci) runs the listed suites.

## Integration tests in CI

`.github/workflows/integration.yml` runs the suites listed in
`.github/integration.json`. It is a workflow of its own and not part of the
required check `ci-ok`, so a failure does not block a merge by itself.

It runs when a pull request changes a listed module (or a module it requires,
shared tooling, the list or the workflow), when a pull request gets or has the
label `integration` (every suite), every night on `main` and by hand. It uses
hosted `ubuntu-24.04` runners only, with read access to the contents and no
secrets. A suite with a [kind cluster](#kind-suites) runs one dataplane on a
pull request, label or not, and all of them at night and by hand.

**A skip fails.** The result of each suite is a table in the job summary.
Every test and subtest is `verified`, `failed` or `not verified`, and only
"all verified" passes. `not verified` means the test skipped, or it is named in
`require` and did not run. A suite also fails when no test ran, when `go test`
fails, when the Docker engine is missing or older than `min_engine`, and when
containers, networks or volumes differ after the run. Write a test that needs
something so that it skips or fails without it.

`module` is a module of `modules.json` or an example (`examples/<name>`); its
suite runs when the example or a module it requires changes.

Add a suite like this:

```json
{
  "module": "hostexec",
  "suite": "docker",
  "run": "^TestIntegration",
  "min_engine": "28.0",
  "require": ["TestIntegration/docker", "TestIntegrationStartContainerCleanup"],
  "images": {"HOSTEXEC_DOCKER_IMAGE": "alpine:3.25@sha256:<digest>"},
  "containers": {"HOSTEXEC_DOCKER_CONTAINER": "alpine:3.25@sha256:<digest>"}
}
```

- `images` are pulled first; the variable holds the reference.
- `containers` are started (`sleep 3600`) and removed by `gox`; the variable
  holds the name.
- `"docker": true` asks for the engine check and the comparison when a suite
  lists no image, for tests that create containers or networks themselves.
- Every image in the list is pinned by digest. Nothing updates the digests
  automatically. Images that the tests name themselves are not checked.

### Kind suites

A suite with a `cluster` runs against a throwaway [kind](https://kind.sigs.k8s.io)
cluster with Calico: one control plane and two workers, dual-stack, with
Felix's `defaultEndpointToHostAction` set to `Drop`. With the eBPF data plane,
`coredns` and `calico-kube-controllers` are kept on the workers: a Pod on the
control-plane node cannot reach the API server on that node then.

```json
{
  "module": "workload/kubernetes",
  "suite": "kind",
  "run": "^TestIntegrationKind",
  "min_engine": "28.0",
  "require": ["TestIntegrationKindPolicies"],
  "cluster": {
    "dataplanes": ["iptables", "nftables", "ebpf"],
    "images": {"EXAMPLE_IMAGE": "registry.example.com/tool:1@sha256:<digest>"}
  }
}
```

- `dataplanes`: each one is a job of its own. The first runs on pull requests.
- `images`: every node pulls them; the variable holds the reference. Start
  Pods from them with `imagePullPolicy: Never`.
- `timeout`: the limit of `go test`, `15m` unless set and at most `18m`. It is
  part of the 21 minutes that setting up the cluster and testing have together.
- `require`, `run` and `min_engine` are as for other suites. A suite with a
  `cluster` has no top-level `images` or `containers`.

The tests get this environment. Without it they skip, which fails the suite.

| Variable | Value |
| -------- | ----- |
| `KUBECONFIG` | the kubeconfig of the cluster, in a temporary directory |
| `KIND_DATAPLANE` | `iptables`, `nftables` or `ebpf` |
| `KIND_CANARY_IPV4`, `KIND_CANARY_IPV6` | a container outside the cluster, on its network |
| `KIND_CANARY_TCP_PORT`, `KIND_CANARY_UDP_PORT` | where it answers: [agnhost](https://pkg.go.dev/k8s.io/kubernetes/test/images/agnhost) `netexec` over HTTP and UDP |
| `KIND`, `KIND_CLUSTER` | the kind binary and the cluster's name, for example to load an image a test built |

`kubectl` comes from the machine. Tests need not remove what they create in
the cluster, and should not after a failure: `gox` then prints the Pods, the
logs of Calico and the events of `default` and of the namespaces the tests
added (of every namespace when setting up failed after the cluster was made),
before it deletes the cluster. This has 90 seconds of its own.

To test something built from the repository, build an image, load it with
`"$KIND" load docker-image <image> --name "$KIND_CLUSTER"` and start the Pod
with `imagePullPolicy: Never`. Tag the image `:$KIND_CLUSTER`: `gox` removes
images with that tag, also when the test did not get to it. Anything else a
test creates on the Docker engine it must remove itself.

After the run, failed, timed out or interrupted, `gox` deletes the cluster,
the canary, their network and the images it pulled, and fails the suite if a
container, network, volume or image differs from before. After a run that was
cut short it repeats the removal until nothing new has appeared for ten
seconds, because the engine finishes what it had accepted. It does not touch
images, clusters or kubeconfigs that were there before.

The versions are pinned under `kind` in `.github/integration.json`: the kind
binary and `calico.yaml` by checksum, the node, canary and Calico images by
digest. To upgrade, change them together and check that every dataplane passes.

The suite `kind` of `scripts` is a smoke test of the cluster itself. Kind needs
a rootful Docker engine, or a rootless one with cgroup delegation, on
`linux/amd64`:

```sh
make integration MODULE=scripts DATAPLANE=nftables
```

Run the other suites locally with `make integration MODULE=hostexec` (add `RACE=1`
for the race detector). Use a Docker engine that nothing else is using, or the
comparison reports other programs' objects. The tests also see your own
environment variables, so unset those that point at real targets.

What it cannot see: a test that returns early without calling `t.Skip` counts
as passed, and a subtest that is never started is noticed only if `require`
names it. Images left on the engine are not compared.

## Coverage

Coverage is reported per module (`make cover`). The CI gate is **patch
coverage**: at least 80% of the changed lines that contain statements must
be covered by tests. A repository-wide percentage target would only reward
tests written for the number; patch coverage keeps new code tested without
that pressure.
