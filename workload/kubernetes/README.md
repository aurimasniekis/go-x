# workload/kubernetes

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/workload/kubernetes.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/workload/kubernetes)

Isolated workload Pods on Kubernetes: an `isolation.Platform` of
[workload/isolation](../isolation/README.md). A workload reaches one gateway and
nothing else. The platform checks that from inside the Pod before the workload's
container exists, refuses when it cannot be shown, and deletes the Pod when it
can no longer be confirmed. The network plugin is replaceable; Calico is the
first.

It talks to the API server with `net/http` and does not depend on client-go.

## Install

```sh
go get github.com/aurimasniekis/go-x/workload/kubernetes@latest
```

## Usage

```go
api := kubernetes.API{URL: "https://cluster.example.com:6443", Client: client}
network, err := calico.New(api)
if err != nil {
  return err
}
p, err := kubernetes.New(api,
  kubernetes.Gateway{
    Namespace: "gateways", Selector: map[string]string{"app": "gateway"},
    FirstPort: 31000, LastPort: 31999, ClosedPort: 9999,
    Controller: myGateway, // listens on the ports, closes connections
  },
  kubernetes.Namespaces{Workload: "workloads", Control: "controls"},
  network, "registry.example.com/podgate@sha256:...",
  kubernetes.WithGatewayIngress(),
  kubernetes.WithNodeCanary(5111), // or WithHostControl, see below
  kubernetes.WithSeccompProfile("gox.json"), // a file on every node, see below
)
if err != nil {
  return err
}
in, err := p.Prepare(ctx, isolation.Launch{
  ID: "build-42", Generation: 1, Image: "registry.example.com/build:1",
  Command: []string{"/build"}, DNS: true,
  Profile: isolation.Profile{Waive: map[isolation.Guarantee]string{
    isolation.NoVsock: "nothing on our nodes listens on vsock",
  }},
})
if err != nil {
  return err // *isolation.RefusedError when the isolation cannot be shown
}
defer in.Close(ctx)
if err := in.Start(ctx); err != nil {
  return err
}
code, err := in.Wait(ctx)
```

## A waiver does not cover what was reached

A waiver in the profile stands for evidence that could not be had. When an
attempt **reaches** what a guarantee forbids, the workload is refused all the
same, unless the platform was also given `WithAcceptReached` for that guarantee;
then it runs and a warning is logged. It can be given for `network.no_host`,
`network.no_metadata` and `host.no_vsock` only.

## vsock

Under the runtime's default seccomp profile a 32-bit program may be able to open
a vsock socket (it can on kind), and the workload is then refused. Install the
profile that the module brings on the nodes and name it with
`WithSeccompProfile`: see [the seccomp
profile](docs/running.md). A waiver is then enough.

## The canary on the node

**Without one of these, every launch with the default profile is refused**, with
`network.no_host` "partial". That a Pod cannot send UDP to its node can be shown
only when something on the node answers:

- `WithNodeCanary(port)`: you run the canary on every node, for example with
  [this DaemonSet](docs/canary.md), and the cluster has two nodes or more.
- `WithHostControl(namespace)`: the platform runs it on the workload's node for
  each start gate, and a privileged control Pod, in a namespace of its own that
  admits them. The workload namespace keeps the `restricted` standard.

`New` refuses both together. A canary that is not seen answering before and
after the probe makes the guarantee "unknown", which is refused as well. See
[the canary on the node](docs/canary.md).

The rights that `WithHostControl` needs in its namespace, `nodes` here, besides
[the platform's other rights](docs/rbac.md):

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: gox-platform
  namespace: nodes
rules:
  - apiGroups: [""]
    resources: [pods, configmaps]
    verbs: [get, list, create, delete]
  - apiGroups: [""]
    resources: [pods/log]
    verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: gox-platform
  namespace: nodes
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: gox-platform}
subjects: [{kind: ServiceAccount, name: platform, namespace: platform}]
```

## How long a start takes

`Prepare` and `Start` each take about 20 seconds: each runs the start gate, and
an attempt that must fail waits three seconds, so that one lost packet does not
read as a blocked target.

## Guides

- [Running workloads](docs/running.md): the cluster, the helper image, the
  gateway, errors and cleanup.
- [What is checked](docs/isolation.md): the start gate, the evidence for each
  guarantee and the limits.
- [The canary on the node](docs/canary.md): how UDP to the node is tried.
- [Networks](docs/networks.md): what is read from Calico, and how to write a
  network for another plugin.
- [Access rights](docs/rbac.md): the RBAC rules, and who may write what.

## Compatibility

The states are those of `isolation.Support`. Nothing is "verified" yet: the
integration suite runs on [kind](https://kind.sigs.k8s.io) on hosted CI
runners, which is not a real cluster.

| Cluster | State | Basis |
| ------- | ----- | ----- |
| Calico 3.33.1, iptables, nftables or eBPF data plane, Kubernetes 1.36, amd64 | implemented but unverified | the integration suite on kind: one control plane and two workers, dual-stack |
| Calico on a cloud or bare-metal cluster, other versions, arm64 | implemented but unverified | never run |
| Another network plugin through `kubernetes.Network` | experimental | never run; the default profile refuses it |
| Windows nodes | unsupported | refused |
| Calico that accepts traffic from Pods to the node, allows source spoofing, or whose settings, tiers, network sets or host endpoints cannot be read | incompatible | refused |
| A cluster without Calico, with only this package's Calico network | incompatible | refused |

## Limits

- A change of policies by someone with the rights to make it is found, not
  prevented; the workload has the wider access until then.
- Open connections outlive policy changes; your gateway has to close them.
- `host.no_vsock` is partial where no control Pod can open a vsock socket
  (`WithHostControl` gives one that can), and missing where a
  32-bit program can open a vsock socket (seen on kind under `RuntimeDefault`),
  which takes `WithSeccompProfile`, or a waiver and `WithAcceptReached`.
- `WithHostControl` makes the platform's account root on every node; see
  [access rights](docs/rbac.md).
- Injected files are kept in ConfigMaps and must hold nothing secret.

See [what is checked](docs/isolation.md) for the rest.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
