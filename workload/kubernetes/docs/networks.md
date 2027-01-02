---
title: Networks
weight: 18
summary: What the Calico network reads and creates, and how to write a network for another plugin.
---

## Calico

The package `calico` creates ordinary Kubernetes NetworkPolicies: a default
deny for ingress and egress in the workload namespace, and one egress policy
per workload generation.

Policies see the port of the destination Pod, after the Service has translated
it. A rule that names a Service port allows nothing. The platform only ever
names target ports, and `Apply` refuses a port that it can tell to be a
Service port.

It reads the settings that Felix runs with: the environment of the
`calico-node` DaemonSet first, then every `FelixConfiguration`, those of single
nodes included. The environment includes the ConfigMaps named by `envFrom`,
which the account has to be allowed to read. A setting taken with `valueFrom`,
or one that a Secret or an unreadable ConfigMap may set, counts as not holding. A configuration file on a node is not
seen.

It also reads the tiers, the network sets of every namespace and the host
endpoints; see [what is checked](isolation.md). The preflight refuses where the
account may not list them.

The API server of Calico shows the policies of Kubernetes as policies named
`knp.default.`. Such a copy is left out, and judged as the policy of Kubernetes
it comes from, only if it carries the UID that Calico derives from that
policy's. Every other policy with such a name is judged like any other policy
of Calico. The copies are tried on the fake cluster of the tests only.

`WithDaemonSet` names the DaemonSet of an installation by the Tigera operator.

## Another plugin

Implement `kubernetes.Network`. Its support state is then
`isolation.Experimental`, whatever it reports about itself, and a profile has
to allow that state. Calico is the only plugin that the integration suite
covers.

The rules for an implementation:

- Answer only with what is known. What cannot be read or understood is an
  error; never "nothing found" and never nil.
- `Capabilities` reports the three features as true only with evidence of the
  effective settings.
- `Verify` returns nil only if the default deny and the policy of the workload
  are there exactly as made.
- `Widening` names every other policy, of every kind that the plugin knows,
  that may select the Pod and allow anything.
- `Exposed` names everything that lets another source reach the target ports of
  the gateway, including that no ingress rule is in force at all.
- `Programmed` returns nil only with positive evidence that the rules are in
  force for that Pod, and `ErrNoSignal` where the plugin has none. The probe
  decides either way.
- `Watch` calls its function whenever an answer may have changed, including
  after it may have missed something. A plugin that cannot watch waits for the
  context.
- `Remove` deletes only what carries all of `Rules.Labels`.
- The Pod can have `Rules.AddedLabels` besides `Rules.Labels`, which Kubernetes
  copied from its node: `Widening` judges selectors by both.

The platform waits four call timeouts for a method, and `Watch` until its
context ends. A method that panics or does not return gives an error that
matches `ErrCaller`. A type that embeds `*calico.Network` is experimental like
any other.

Run `isolationtest` and repeat the measurements on a real cluster before you
rely on it.
