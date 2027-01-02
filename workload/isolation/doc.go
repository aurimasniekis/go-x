// Package isolation names the isolation guarantees of a workload, reports
// how well each one holds, and refuses to run a workload without them. It is
// also the contract between callers and the platforms that start workloads.
//
// The package isolates nothing by itself: a [Platform] does that. It gives
// platforms and callers one vocabulary and one rule for saying no.
//
//   - A [Guarantee] names one property, such as [NoHost].
//   - A [Report] holds one [Finding] per guarantee: a [Level] and the
//     [Evidence] it rests on.
//   - [Report.Check] compares a report with a [Profile] and returns a
//     [*RefusedError] that lists every problem. The zero Profile demands
//     every guarantee. A caller can waive one with a written reason.
//   - A [Platform] starts workloads described by a [Launch] and fails closed.
//     One that is a [NoNetworkPlatform] can also run them without any network,
//     and an instance that is a [LogFollower] streams its output.
//
// The package probe tries the network from inside a workload, and the package
// isolationtest tests a Platform against the contract.
//
// # Refusing by default
//
// A guarantee counts only if it is [Enforced] and the evidence is a read-back
// of the configuration ([ByConfig]) or an attempt that had a positive control
// ([ByProbe]). A version number alone ([ByVersion]) never counts, and a
// guarantee that a report does not mention is refused.
//
// # Zero values and concurrency
//
// The zero Profile is the strictest one. The zero Report passes no Profile
// that demands anything. Values of this package are plain data: reading them
// concurrently is safe, changing their maps or slices while another goroutine
// reads them is not. The concurrency of a Platform and an Instance is
// described on the interfaces.
package isolation
