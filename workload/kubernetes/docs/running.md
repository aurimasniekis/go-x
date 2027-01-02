---
title: Running workloads
weight: 10
summary: Set up the cluster, build the helper image, write the gateway's controller, handle errors and clean up.
---

## What you need

- Kubernetes with Calico. Felix must drop traffic from a Pod to its node
  (`defaultEndpointToHostAction: Drop`) and keep source spoofing disabled. The
  environment of the `calico-node` DaemonSet overrides the
  `FelixConfiguration` resource, and the manifest `calico.yaml` sets `ACCEPT`
  there:

  ```sh
  kubectl -n kube-system set env ds/calico-node FELIX_DEFAULTENDPOINTTOHOSTACTION=DROP
  ```

- With the eBPF data plane, no Pod that needs the API server on a node that
  runs it: with `Drop` it does not reach it from there. Seen on kind with
  `coredns` and `calico-kube-controllers` on the control-plane node.
- Three namespaces: one for workloads only, which enforces the Pod Security
  Standard `restricted`; one for the Pods the gate is checked with, which
  enforces it too; and the gateway's.
- An account with [these rights](rbac.md).
- Something that answers UDP on the nodes, [a canary](canary.md): run by the
  platform with `WithHostControl`, or by you with `WithNodeCanary`, which also
  needs two nodes that take ordinary Pods.
- The helper image.

## The helper image

The start gate, the Pods it is checked with and the assembly of injected files
are the program `cmd/podgate`. Build it and put it at `/podgate`:

```sh
CGO_ENABLED=0 GOOS=linux go build -o podgate   github.com/aurimasniekis/go-x/workload/kubernetes/cmd/podgate
```

```dockerfile
FROM scratch
COPY podgate /podgate
```

Build it from the same version of the module as your program, and name it by
digest. It is also what the gate runs from, so whoever can change the image can
pass the gate.

## The client of the API server

`kubernetes.API` takes your own `*http.Client`; the package reads no
kubeconfig. Inside a cluster it needs the cluster's CA and the service account
token, which the kubelet replaces from time to time, so read the file for every
request:

```go
const account = "/var/run/secrets/kubernetes.io/serviceaccount/"

type bearer struct{ next http.RoundTripper }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
  token, err := os.ReadFile(account + "token")
  if err != nil {
    return nil, err
  }
  r = r.Clone(r.Context())
  r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
  return b.next.RoundTrip(r)
}

func client() (*http.Client, error) {
  ca, err := os.ReadFile(account + "ca.crt")
  if err != nil {
    return nil, err
  }
  roots := x509.NewCertPool()
  if !roots.AppendCertsFromPEM(ca) {
    return nil, errors.New("no certificate in ca.crt")
  }
  transport := http.DefaultTransport.(*http.Transport).Clone()
  transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
  return &http.Client{Transport: bearer{transport}}, nil
}
```

An `http://` URL is accepted, for `kubectl proxy` on the same machine. It sends
whatever the client adds, a token included, in clear text.

## The gateway

The gateway is the application's: ordinary Pods, without another source NAT
between them and the workloads. Each workload generation gets a Service of its
own in the gateway's namespace, which maps the ports the workload uses (80 and
443 by default, and 53 for DNS) to target ports that only this generation has.
A `Launch.Ports` that is empty but not nil is refused.
The gateway:

1. listens on the target ports when `Controller.Attach` is called;
2. accepts them only from `Attachment.Sources` after `Controller.Admit`;
3. stops listening and **closes every connection** of the generation when
   `Controller.Detach` is called. A connection that is open survives every
   change of a network policy, so nothing else ends it. The ports are reused
   only after `Detach` returned nil.

It also listens on `Gateway.ClosedPort`, which no workload may reach.

A Pod's own node can always connect to it, whatever the policies say, so the
gateway's ports are open to processes on its node.

The target ports are reserved in the gateway's namespace, one ConfigMap per
port, under the same name for every name prefix: two programs with gateways in
one namespace never have the same port at the same time, whether or not their
ranges overlap.

The gateway Pods need an ingress policy that admits the target ports of a
generation from its Pod only, and the closed port from the control namespace.
Without it, any Pod without an egress policy could connect to those ports, and
a Pod that got a workload's old address could too. With `WithGatewayIngress`
the platform creates both; the first ingress policy of a Pod denies all other
ingress, so the gateway's other ports then need policies of their own. Without
the option, write them yourself, for example from `Attachment.Labels`:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: gateway-from-build-42
  namespace: gateways
spec:
  podSelector:
    matchLabels: {app: gateway}
  policyTypes: [Ingress]
  ingress:
    - from:
        - namespaceSelector:
            matchLabels: {kubernetes.io/metadata.name: workloads}
          podSelector:
            matchLabels: {} # all of Attachment.Labels
      ports:
        - {protocol: TCP, port: 31000} # the targets of Attachment.Ports
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: gateway-from-controls
  namespace: gateways
spec:
  podSelector:
    matchLabels: {app: gateway}
  policyTypes: [Ingress]
  ingress:
    - from:
        - namespaceSelector:
            matchLabels: {kubernetes.io/metadata.name: controls}
      ports:
        - {protocol: TCP, port: 9999}
```

Create it in `Controller.Attach`. The platform checks it and refuses a workload
without one.

## The seccomp profile

Under the runtime's default seccomp profile (`RuntimeDefault`) a 32-bit program
may be able to open a vsock socket: it can on kind with containerd. The module
brings a profile that refuses that. Write it, put it on **every** node that
workloads can run on, and name it:

```sh
# in your program's module, so that it is the same version
go run github.com/aurimasniekis/go-x/workload/kubernetes/cmd/podgate seccomp --arch amd64 > gox.json
# on each node of that architecture
install -D -m 0644 gox.json /var/lib/kubelet/seccomp/gox.json
```

```go
kubernetes.WithSeccompProfile("gox.json")
```

`SeccompProfile(arch)` returns the same content. It is the default profile of
Docker for a container without capabilities, with `socketcall` answering "no
such system call". 32-bit x86 programs that make their sockets with it, Go
programs built for 386 among them, then have none. The path is relative to the
kubelet's seccomp directory. A Pod on a node without the file does not start.
The platform cannot read the file: what the profile refuses counts only as far
as the checks of each workload find it.

## Profiles

Do not count on `host.no_vsock` being enforced. A Pod is shown to be refused a
vsock socket only beside a control that can open one. `WithHostControl` gives
such a control. The ordinary control Pods run under the runtime's default
seccomp profile and are one only where that profile lets them, as on kind.
Without a control the guarantee is partial and the profile has to waive it.
Where a socket **could** be opened in the workload's Pod, install [the seccomp
profile](#the-seccomp-profile), or give the platform
`WithAcceptReached(isolation.NoVsock)` besides: a waiver covers only what was
not shown. The waiver:

```go
profile := isolation.Profile{Waive: map[isolation.Guarantee]string{
  isolation.NoVsock: "our nodes are not virtual machines with a host to reach",
}}
```

The workload's container runs as `Launch.User`, or as the user of the image,
which has to be a number other than root: otherwise `Start` fails with the
kubelet's message.

## What is created

Per workload generation: an anchor ConfigMap in each namespace, one ConfigMap
per reserved port and the Service in the gateway's namespace, the egress policy
and the Pod in the workload namespace, ConfigMaps with the injected files, and,
only while a check runs, a neighbor Pod and a control Pod in the control
namespace and, with `WithHostControl`, a privileged control Pod and a canary in
its namespace. Once per namespace, and never removed: the default deny of the
workload namespace and the gateway's allowance for the control namespace.

## Errors

| Error | Meaning |
| ----- | ------- |
| `*isolation.RefusedError` | the isolation cannot be shown; the problems name the guarantees |
| `ErrInvalidLaunch` | the launch cannot be used |
| `ErrExists` | objects of this generation exist; they are left alone |
| `ErrNoPorts` | the port range is used up |
| `ErrCaller` | a function of yours failed, panicked or did not return in time |
| `ErrEvicted` (from `Wait`) | the Pod was evicted, preempted by its kubelet, or its node shut down |
| `isolation.ErrBroken` (from `Wait`) | the isolation was lost or could not be confirmed |
| `isolation.ErrStopUnconfirmed` | nothing shows that the container stopped, for example because someone else deleted the Pod |
| `*APIError` | the API server refused a request |

## Cleaning up

`Close` removes everything of an instance. Call `Sweep` when your program
starts, and from time to time: it removes what a crash left, after telling the
gateway to detach. Its `keep` function says which generations still run. What is
left of a `Validate` of another process is removed only once it is older than
twice the gate and call timeouts together.
Objects are recognised by their labels, annotations and derived names; what
does not match is never touched.

## Limits of the workload

`WithResources` sets limits for CPU, memory and ephemeral storage; there are
none by default. The number of processes cannot be limited per Pod: set
`podPidsLimit` in the kubelet. `WithRuntimeClass` runs workloads in a
sandboxing runtime.

Not supported: `Launch.Subnet`, an injection with `Copy`, a user given by name
or root, and `Launch.GatewayToken`, which is never asked for. The two output
streams of a Pod are one log, which `Logs` writes to stdout.
