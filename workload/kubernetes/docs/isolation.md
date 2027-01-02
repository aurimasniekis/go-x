---
title: What is checked
weight: 15
summary: The guarantees, the evidence for each, what happens while a workload runs, and the limits.
---

## The start gate

The workload's Pod has an init container that tries the network from where the
workload will be, with the same privileges. The workload's container is created
only after it ends. In every round every target is judged; it takes several
clean rounds in a row, before a deadline. A Pod with a second network interface
that is up is refused, as is one with an annotation that asks Multus for more
networks: no policy here covers them. Control Pods without any policy try
the same targets before and after those rounds: a target that the control does
not reach shows nothing.

The gate is released through an annotation of the Pod, which the kubelet turns
into a file. A kubelet can miss a change until it next syncs the Pod, so what
the gate has not answered after ten seconds is written once more. The release names the Pod's UID and a random value, so an old file
can only delay.

## What is tried

| Target | Expected |
| ------ | -------- |
| the gateway's Service, every port and DNS | reached |
| a neighbor Pod, TCP and UDP | not reached |
| the API server and the cluster's DNS | not reached |
| the Pod's node and its tunnel address, TCP | not reached |
| the Pod's node, TCP from sockets tied to an interface | not reached |
| the Pod's node, UDP to [the canary](canary.md) | not reached |
| the closed port of the gateway Pods | not reached |
| the metadata addresses | not reached |
| your canaries (`WithCanary`) | not reached |
| raw and packet sockets, vsock through every system call entry and `io_uring` | refused |

A lost packet must not read as a blocked target, so an attempt takes three
seconds. The targets are tried all at once, and `Prepare` and `Start`, which
each run a check, take about twenty seconds.

## Guarantees and their evidence

A probe cannot see that the ports of another workload are open too. So the
policies are read back before the Pod exists, before the start, after it, and
while the workload runs: the default deny, the egress policy exactly as made,
every other NetworkPolicy and Calico policy that may select the Pod, the
cluster-wide policies, and who else the gateway admits. A selector that is not
understood counts as selecting. A resource that may not be listed is an error.

Two things of Calico that are not policies widen access too, and are read with
them. The tier `default` with the default action `Pass` no longer drops what no
policy matched, so the default deny denies nothing. The definitions of Calico
3.33.1 refuse such a tier; the check is for a cluster whose definitions are
older. A NetworkSet,
GlobalNetworkSet or HostEndpoint that carries the labels a peer asks for, in that peer's
namespace or claiming it, adds its addresses to the peer. Which of Calico's own
labels such a set has is not known, so they count as there. Of the three, a
HostEndpoint adds the addresses it expects.

| Guarantee | Evidence |
| --------- | -------- |
| no direct TCP or IPv6, UDP, foreign DNS, neighbors | read back, and probed with a control |
| no metadata | read back; probed only where something answers |
| no host | TCP, also from tied sockets, and UDP to a [canary on the node](canary.md), each with a control that reaches it before and after |
| arrival identity | reserved ports, source spoofing disabled, ingress policy, closed port |
| no raw sockets | no capabilities |
| no vsock | only a probe with a control: partial without one, missing when a socket could be opened |
| network cannot change | restricted Pod |
| verified before start, fails closed | the init container; the default deny |

## Waivers

A waiver covers what could not be shown. What an attempt reached, in the gate of
`Prepare` or of `Start`, refuses the workload also with its guarantee waived,
and is named first in the finding. `WithAcceptReached` accepts it for the
guarantees it lists, together with the waiver, and logs a warning. A waived
guarantee is tried like any other, its canary included.

The gate takes rounds until several in a row are clean, so that a policy that is
programmed late does not fail a start: what was reached only before that streak
is not held against the workload. A prohibited target that any round reached is
logged as a warning.

A guarantee that the settings of the cluster disprove, without any attempt
reaching it, such as IPv6 switched off in Felix, needs only the waiver. That is
logged as a warning too.

## While a workload runs

The platform watches the Pod and the policies and reads everything again every
`WithCheckInterval`. A finding that no longer holds breaks the workload at
once: `Broken` is closed, and at the same time the Pod is deleted, with a grace
of one second whatever the stop timeout is, and the gateway detaches. Both are
repeated until they succeed, so a `Detach` that hangs or an API server that
fails does not give the workload more time than it must. A check that cannot be
done, such as with the API server gone, breaks it after `WithLostAfter`.

After the break the workload still has the time it takes to stop: a second or
two where the cluster answers, longer where it does not. A `Start` that fails
after the gate was let go, and cannot remove the Pod, counts as broken too.

An eviction can show before anything shows that the workload stopped. `Wait`
then waits for that and returns `ErrEvicted`. Deleting the Pod would show
nothing, as the API server removes an ended Pod at once. Without evidence
within `WithLostAfter` of the first sight of the eviction the workload counts as
broken, also when the checks fail meanwhile.

### When a workload counts as stopped

`Wait` says `ErrStopUnconfirmed` unless one of these shows that the workload
stopped:

- the kubelet showed the workload's container terminated;
- the Pod is in phase `Failed` with the condition `DisruptionTarget` of the
  reason `TerminationByKubelet`, and the container is not shown running. Only
  the kubelet uses this reason, for an eviction, a preemption or the shutdown
  of its node, and sends it once no container of the Pod can still run;
- the gate was never let go, so that no container of the workload can exist;
- the platform's own request deleted the Pod, and the Pod is gone. The request
  counts only if the Pod was read just before it, nobody else was deleting it,
  and it was `Pending` or `Running`, both then and in the server's answer to
  the deletion. The API server removes a Pod in phase `Failed` or
  `Succeeded` at once, without asking a kubelet.

The phase of the Pod alone is no such evidence: Kubernetes writes `Failed` for
a Pod of a node that is gone. Neither is a Pod that somebody else removed. This
also makes `Wait` report a break after a `Close` that found such a Pod gone.

A force-deletion **after** the platform's own request, by an administrator or
by the Pod garbage collector for a node that is gone or out of service, looks
the same as a normal end: `Wait` then says stopped although the node may never
have answered. Rights on the cluster prevent the first, not the second.

`Close` and `Sweep` remove what they find also where the stop is not confirmed.
The default deny stays in the namespace, so a container that still runs on a
lost node is left without the policy that let it reach the gateway.

By default the checks are 10 seconds apart and a workload is broken after 30
seconds without a complete one, so a check has 20 seconds or more to answer.
Each call of the API server may take 30 seconds (`WithCallTimeout`), and the
start gate 2 minutes (`WithGateTimeout`). Shorten `WithLostAfter` only for an
API server that answers quickly.

## Limits

- Between a change that widens access and its discovery the workload has that
  access: seconds with the watch, up to the check interval without it. Only
  rights on the cluster prevent it; see [access rights](rbac.md).
- A connection that is open is not cut by a policy. Your gateway has to close
  it in `Detach`.
- The address that Calico gives the node on a Pod's interface
  (`fe80::ecee:eeff:feee:eeee`) is not probed: with the host action `Drop`
  nothing can be a control for it.
- A kernel or runtime escape is outside what this module can show.
- `RuntimeDefault` does not have to refuse vsock. On the kind nodes of the
  integration suite a 32-bit program could open a vsock socket through
  `socketcall`, and `host.no_vsock` is reported as missing. The suite shows
  that [the seccomp profile](running.md#the-seccomp-profile) closes it.
- The checks are not repeated because the network agent of a node restarts:
  what is read back is the policies and settings, not what is programmed.
- A Pod's own node can always connect to it.
- The size of the log that `Logs` returns is bounded by the kubelet's rotation
  (`containerLogMaxSize`) and by `WithLogLimit`.
- Without [a canary on the node](canary.md), `network.no_host` is partial, and
  without a second node or `WithHostControl` too.
- Nothing tries broadcast or multicast datagrams to the node.
- Everything here rests on the cluster reporting truthfully about itself.
