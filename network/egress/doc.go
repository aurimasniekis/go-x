// Package egress decides what the operations of a forward proxy may do. A
// [Decider] implements gateway.Decider of gateway/core from a live rule set of
// policy/core, an emergency document, approvals of approval/core and references
// to credentials of credential/core.
//
// [Compile] and [CompileEmergency] make the [Rules] that a [Source], such as a
// policy/live value, serves; [New] makes the Decider over two sources.
// [Decider.Decide] is for the gateway and [Decider.Resolve] for a DNS server in
// front of it. [InspectionPolicy] turns the TLS settings of one level into a
// guard policy. A WebSocket upgrade that the gateway
// sees needs a rule that says so, [ObligationWebSocket]; a tunnel is opaque and
// can carry one without it. [Rules.Warnings] names rules that compile but
// probably do not do what was meant.
//
// Every failure refuses: rules that are missing or stale, a rule that fails, an
// obligation this package does not know, and an approval store that does not
// answer.
//
// The zero Decider refuses everything and the zero Rules are refused. Decider
// and Rules are safe for concurrent use.
package egress
