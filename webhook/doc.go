// Package webhook sends signed outgoing webhooks, with its state in SQLite.
//
// [Install] the tables, make a [Hooks] with [New], register receivers with
// [Hooks.CreateEndpoint] and record events in the transaction of the change
// that caused them with [Hooks.Enqueue]. [Hooks.Run] sends them: every
// receiver has its own delivery, retried on its own schedule, and receivers
// known to be slow or dead share at most half of the concurrent sends, so they
// do not hold up the rest for long. Receivers check a request with [Verify].
//
// [Event.EndpointID] sends one event to one endpoint, for a test.
// [Endpoint.Timeout] and [Endpoint.MaxAttempts] give a receiver limits of its
// own. [WithAttemptHook] records something of the application's with every
// attempt, and [Hooks.PurgePreview] shows what [Hooks.Purge] would remove.
//
// Delivery is at least once and unordered. A receiver can get the same event
// again and drops repeats by the "id" of the body, which is signed.
//
// Endpoint URLs are checked against a netpolicy.Policy when saved and before
// every send, and the address a name resolves to is checked when the
// connection is made. [WithNetworkPolicy] looks the policy up at each send,
// for rules that change while the Hooks is in use. Secrets are stored sealed by a [Sealer] and returned
// only when made. Response bodies and headers are never stored or logged.
//
// A [Hooks] is safe for concurrent use. Its zero value is not usable.
package webhook
