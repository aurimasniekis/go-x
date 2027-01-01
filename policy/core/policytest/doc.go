// Package policytest tests policies: it runs a [Suite] of cases against a
// compiled program, reports which rules the cases covered and compares what two
// programs decide for the same inputs.
//
// # Entry points
//
// [ParseYAML] and [ParseJSON] read a test file. [Run] runs it and returns a
// [Report] with the failures and the [Coverage]; [Check] is Run inside a Go
// test. [Compare] evaluates cases with two programs and returns a [Comparison]:
// what is newly allowed, newly denied, newly needs an approval, which
// obligations or typed results changed and which cases start or stop failing.
//
// # Time
//
// Each case is evaluated at its own now. A case without one uses [WithClock],
// read once per case, so both programs of a comparison see the same time. The
// clock of the engine that compiled a program does not decide "now" here.
//
// # Concurrency and zero values
//
// The functions keep no state and are safe for concurrent use with programs
// that are. A Suite must not change while it is in use. The zero Suite has no
// cases and is refused.
package policytest
