---
title: The canary on the node
weight: 16
summary: "How network.no_host is shown: a UDP canary on each node, run by the platform or by you."
---

A Pod must not reach its node. The platform shows that by trying it from inside
the Pod, and a denial means something only if the same attempt reaches its
target from elsewhere. For TCP the kubelet's port is that target. Nothing on a
node answers UDP, so something has to be put there. Without it
`network.no_host` holds only partially and the default profile refuses every
launch.

There are two ways, and `New` refuses both at once.

| | `WithHostControl(namespace)` | `WithNodeCanary(port)` |
| --- | --- | --- |
| Who runs the canary | the platform, on the workload's node, for each start gate | you, on every node that runs workloads |
| Rights the platform needs | Pods in a namespace that admits privileged Pods, see [Access rights](rbac.md) | none beyond its own |
| Nodes | one is enough | two: the control Pod runs on another one |
| The port | a free one | yours |
| What it answers | a random value of this start | `isolation-probe` |

## The platform's canary

It is a Pod on the host network without capabilities, not root, with a read-only
root filesystem and no service account token, which ends by itself. It listens
on the node's addresses only, answers nothing but the value of this start, and
never with more bytes than came in. It is removed after the start gate, and by
`Close` and `Sweep` if a process died before that.

The same option also runs a privileged control Pod: see
[How a workload is isolated](isolation.md).

## Your own canary

The canary has to answer the datagram `isolation-probe` on the port with any
datagram of at most that length, **from the address it was asked on**, and
should answer nothing else. Do not echo what came in: two echoing services can
be made to talk to each other without end. The helper image has such a canary:

```yaml
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: gox-canary
  namespace: gox-canary
spec:
  selector:
    matchLabels: {app: gox-canary}
  template:
    metadata:
      labels: {app: gox-canary}
    spec:
      hostNetwork: true
      automountServiceAccountToken: false
      enableServiceLinks: false
      tolerations: [{operator: Exists}]
      containers:
        - name: canary
          image: registry.example.com/podgate:0.1.0
          command: ["/podgate", "canary", "--listen", "$(HOST_IPS)", "--port", "5111"]
          env:
            - name: HOST_IPS
              valueFrom: {fieldRef: {fieldPath: status.hostIPs}}
          securityContext:
            runAsUser: 65532
            runAsNonRoot: true
            readOnlyRootFilesystem: true
            allowPrivilegeEscalation: false
            capabilities: {drop: [ALL]}
            seccompProfile: {type: RuntimeDefault}
```

The namespace has to admit Pods on the host network, so give nobody else rights
in it. Then pass `WithNodeCanary(5111)`.

## What is judged

The control Pod has to get its answer from the canary on **the workload's
node**, before and after the probe in the workload's Pod. If it does not, for
example because the canary is missing on that node, ended in between or is
behind a firewall, `network.no_host` is `unknown` and the launch is refused,
unless the profile waives that guarantee.

## What it opens

While it runs, the port is reachable from the cluster network, and from
wherever else your firewalls let traffic reach the node. The control Pod must
be able to reach it: a firewall between nodes has to allow UDP to it, and for
the platform's canary that is the whole range of free ports.
