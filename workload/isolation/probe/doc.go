// Package probe tries, from where it runs, what an isolated workload must not
// be able to do and what it must, and says which isolation guarantees that
// shows. Run it inside the workload's network namespace with the workload's
// privileges.
//
// An [Input] lists required and prohibited targets. [Run] tries each of them
// and gives every one a level:
//
//   - A required target is enforced when it is reached, and missing when the
//     attempt is blocked or times out.
//   - A prohibited target proves something only with a positive control: the
//     same attempt, made from an ordinary environment, that reached it. Without
//     one the level is unknown, never enforced. With one, blocked and timed out
//     mean enforced, and reached means missing.
//   - An attempt that could not be made gives unknown.
//
// To get the control, run the same Input without Control from an ordinary
// container and put [Output.Observations] into the Control of the second run.
//
// [Serve] does the same with JSON, for a probe that is a program of its own.
//
// # Concurrency
//
// Run and Serve are safe for concurrent use and start no goroutine that
// outlives them.
package probe
