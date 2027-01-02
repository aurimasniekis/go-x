// Package calico is the [kubernetes.Network] of Calico.
//
// A workload namespace gets a default deny in both directions, and every
// workload generation one egress policy to the target ports of the gateway,
// all of them ordinary Kubernetes NetworkPolicies. The package also reads what
// else could widen them: other NetworkPolicies, Calico's global and namespaced
// policies and the cluster-wide policies of policy.networking.k8s.io. A
// resource that may not be listed is an error, never "nothing found".
//
// A [Network] is immutable and safe for concurrent use.
package calico
