// Package kubernetes runs isolated workloads on Kubernetes: a Pod whose only
// way out is the application's gateway. It is an [isolation.Platform] of
// workload/isolation.
//
// # Entry points
//
// [New] builds a [Platform] from the API server, the [Gateway], the
// [Namespaces], a [Network] and the image of the helper (cmd/podgate). The
// package calico is the first Network. [Platform.Prepare] makes a workload's
// Pod whose container does not exist until a start gate inside the Pod has
// shown that the network is closed; [isolation.Instance] Start lets it pass.
// A workload that loses the evidence for its isolation is [Broken] and its
// Pod is deleted. [Platform.Sweep] removes what an earlier process left.
//
// The application implements [Controller]: its gateway listens on the target
// ports the platform hands out, checks the source address, and closes the
// connections of a workload when told to.
//
// The package talks to the API server with net/http and does not depend on
// client-go.
//
// # Zero values and concurrency
//
// A [Platform] is made with [New] and is safe for concurrent use, as are its
// instances. The zero value of [Platform] is not usable. Several programs may
// share a cluster if their namespaces or name prefixes differ; those that share
// a namespace of gateways share its target ports too, one at a time.
//
// [WithSeccompProfile] and [SeccompProfile] keep a workload from opening a
// vsock socket where the runtime's default seccomp profile does not.
//
// [Broken]: https://pkg.go.dev/github.com/aurimasniekis/go-x/workload/isolation#Instance
package kubernetes
