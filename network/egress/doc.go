// Package egress decides what the operations of a forward proxy may do. A
// [Decider] implements gateway.Decider of gateway/core from a live rule set of
// policy/core, an emergency document, approvals of approval/core and references
// to credentials of credential/core.
//
// [Compile] and [CompileEmergency] make the [Rules] that a [Source], such as a
// policy/live value, serves; [New] makes the Decider over two sources.
// [Decider.Decide] is for the gateway and [Decider.Resolve] for a DNS server in
// front of it. [InspectionPolicy] turns the TLS settings of one level into a
// guard policy. A WebSocket needs a rule that says so,
// [ObligationWebSocket]. [Rules.Warnings] names rules that compile but have no effect
// on an inspected connection.
//
// Every failure refuses: rules that are missing or stale, a rule that fails, an
// obligation this package does not know, and an approval store that does not
// answer.
//
// The zero Decider refuses everything and the zero Rules are refused. Decider
// and Rules are safe for concurrent use.
package egress
