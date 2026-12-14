// Package dreamertest helps test code that uses package dreamer, with no
// model, network or CLI: Backend is a scripted [dreamer.Backend] that returns
// reports and edits workspaces, and Run is the conformance suite every
// [dreamer.Source] passes.
//
// A Backend is safe for concurrent use.
package dreamertest
