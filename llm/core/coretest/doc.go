// Package coretest helps test code that uses [core.Provider]. [Fake] is a
// scriptable provider that records the requests it receives, [FakeFor]
// builds one from a protocol-neutral [Scenario], and [Conformance] is the
// behavioral suite every adapter runs against its own fake HTTP server.
//
// A [Fake] is safe for concurrent use. No type here touches the network.
package coretest
