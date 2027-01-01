// Package policy compiles policies written in Go, JSON or YAML and evaluates
// them to structured decisions: an effect, obligations, advice or typed
// application results, the reasons, and on request an explanation.
//
// # Entry points
//
// [New] builds an [Engine] with the result types, obligation types and
// functions the application knows. [Engine.Compile] checks a [Set] of
// layered [Policy] values against a [Schema] of the input and returns a
// [Program]. [Program.Evaluate] decides one input and [Program.Explain] also
// says how. [ParseJSON], [ParseYAML] and [ParseFS] load policies; [SchemaOf]
// and [ParseSchema] give schemas. [Program.Rules] lists what can run.
//
// The package policytest runs test files, reports rule coverage and compares
// two programs; playground is an HTTP handler for trying policies; the command
// cmd/policy does both on files.
//
// # Enforcing a decision
//
// A [Decision] is not a yes or no. Ask [Decision.Permit], naming every
// obligation type the caller carries out; it refuses a deny, a missing
// approval and an obligation the caller does not know. The zero Decision,
// which accompanies every error, permits nothing.
//
// # Guarantees and limits
//
// Compile bounds what an expression can cost from the limits on the input, and
// refuses method calls, ranges, variables and patterns built at run time. What
// a nested value holds is counted while running. Integer overflow fails.
// Reading an attribute the input does not have is an error, unless the
// expression uses ?. and ??. There is no deadline, CPU or memory limit: one
// expression is never interrupted, and the context is only checked between
// rules. Registered functions are trusted code.
//
// # Concurrency and zero values
//
// An [Engine] and a [Program] are immutable and safe for concurrent use,
// provided the clock, observer and functions given to [New] are. The zero
// Engine has no registered types or functions and the default limits. The zero
// Program is not usable. Inputs must not change while they are being
// evaluated.
package policy
