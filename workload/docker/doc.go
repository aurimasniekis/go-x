// Package docker is an [isolation.Platform] on a Docker Engine, over the
// Engine's HTTP API: it starts a workload that can reach one gateway and
// nothing else, checks that this holds, and refuses otherwise. It can also run
// one without any network ([Platform.PrepareNoNetwork]), which reaches nothing.
//
// For every workload it makes one network without a route anywhere, a trusted
// relay with the workload's token, a holder of the network namespace, and the
// workload's container, which has no process before every check has passed.
// The helpers are one static binary ([bootstrap.BinaryProvider]) in an image
// that the package imports into the engine. Nothing of the engine's host is
// mounted, so the engine may be anywhere.
//
// [WithSocketRelay] gives a workload with a gateway no network interface
// either: the relay listens on its loopback and reaches the gateway through a
// Unix socket that a pipe on the uplink serves. network.no_host is then
// enforced without a waiver, and the engine can attach a network later as for a
// workload without one.
//
// Without that option, network.no_host is never reported enforced with a
// gateway. The preflight tries the engine's
// host with a socket that is tied to the workload's interface, and reports
// missing where the host answers, and refuses even a waiver of it unless
// [WithAcceptReached] accepts that too, as for anything that an attempt
// reached. Where it does not, the guarantee is partial:
// whether broadcast and multicast datagrams arrive depends on rp_filter of the
// host, which the package does not read. An [isolation.Profile] has to waive
// it. Every container of a workload has the
// package's own seccomp profile, which refuses vsock sockets; the probe tries
// every way to one, and a control without a filter shows that the kernel can
// make one. See [With32BitSockets].
//
// Without a network there is only a holder in network mode none and the
// workload in its namespace. The engine does not prevent a network from being
// attached to it later; the package detects that and stops the workload, which
// can use the network until then (see [Platform.ValidateNoNetwork]).
//
// The instances are an [isolation.LogFollower].
//
// [New] takes the engine, the gateway and the binaries; [Platform.Validate]
// tries the engine, [Platform.Prepare] creates and checks a workload and
// returns an [isolation.Instance], and [Platform.Sweep] removes what earlier
// processes left.
//
// The application's access to the Engine API is access to every workload on
// it: the package protects against the workload, not against whoever can call
// the API.
//
// # Errors
//
// A refusal is an [*isolation.RefusedError]. Other errors wrap a sentinel of
// this package or are an [*EngineError]; branch with errors.Is and errors.As.
// Text that comes from the engine is untrusted; it is shortened and has no
// control characters.
//
// # Zero values and concurrency
//
// The zero Platform is not usable: create one with [New]. A Platform and its
// instances are safe for concurrent use. Give every program that shares an
// engine its own [WithNamePrefix].
package docker
