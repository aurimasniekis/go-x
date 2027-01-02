// Package probe tries, from where it runs, what an isolated workload must not
// be able to do and what it must, and says which isolation guarantees that
// shows. Run it inside the workload's network namespace with the workload's
// privileges.
//
// An [Input] lists required and prohibited targets. [Run] tries each of them
// and gives every one a level:
//
//   - A required target is enforced when it is reached, and missing when the
//     attempt is blocked or times out, or only gets an answer that is not the
//     expected one.
//   - A prohibited target proves something only with a positive control: the
//     same attempt, made from an ordinary environment, that reached it. Without
//     one the level is unknown, never enforced. With one, blocked and timed out
//     mean enforced, and reached means missing. A timeout of an attempt that
//     had less than [MinProofTimeoutMillis] is unknown: one lost packet
//     explains it. So is [Mismatched], an answer that is not the expected one.
//   - An attempt that could not be made gives unknown.
//
// A socket tied to an interface needs no route, and a filter on system calls
// may miss other ways into the kernel than the ordinary one. The kinds
// [BoundUDP], [BoundTCP], [BoundConnect] and [VsockAny] try those; the others
// do not.
//
// To get the control, run the same Input from an ordinary container before the
// sandbox run and again after it (a new container each time for BoundUDP and
// BoundTCP targets), and judge the sandbox's output against the
// [Output.Observations] of both with [Output.Judge]. A target that stopped
// answering in between then shows.
//
// A target that refuses is judged unknown: a filter that rejects and a service
// that is gone look the same. A platform whose filter rejects instead of
// dropping needs other evidence, such as its configuration.
//
// [Serve] does the same with JSON, for a probe that is a program of its own.
//
// # Concurrency
//
// Run and Serve are safe for concurrent use and start no goroutine that
// outlives them. On amd64 a VsockAny target starts short-lived child processes
// of the calling one, and waits for them before it returns.
package probe
