package egress

import (
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// The values of the action attribute, [Input.Action].
const (
	// ActionResolve is a name lookup, decided by [Decider.Resolve].
	ActionResolve = "dns.resolve"
	// ActionConnect is a connection to a host and port, before anything is
	// known about what goes through it.
	ActionConnect = "network.connect"
	// ActionRequest is one HTTP request that the gateway can see.
	ActionRequest = "http.request"
)

// The obligation types a rule may use.
const (
	// ObligationCredential names the credential to attach: {reference}.
	// Two different references in one decision give no decision.
	ObligationCredential = "credential.use" //nolint:gosec // the name of an obligation type
	// ObligationApproval asks for an approval before the request runs:
	// {approvers, count, valid_for, decide_in, uses, exclude_originator,
	// exclude_owner, distinct_approvers, min_groups, allow_self_approval,
	// invalidation}. Only approvers is required. count and uses default to
	// 1, valid_for and decide_in are Go durations such as "15m" with the
	// defaults of approval/core. Several obligations make several steps, one
	// for each approvers name.
	ObligationApproval = "approval.require"
	// ObligationBodyLimit limits the request body to {max} bytes; 0 allows
	// none. The smallest of several applies.
	ObligationBodyLimit = "limit.body"
	// ObligationResponseLimit limits the body of the response to {max} bytes;
	// 0 allows none. The smallest of several applies. Without it nothing is
	// limited. It cannot be carried out in a tunnel or on a WebSocket.
	ObligationResponseLimit = "limit.response"
	// ObligationRequestHeaders changes the headers of the request that goes
	// upstream: {set: {name: value}, remove: [name]}, at least one of them.
	// Several are combined, whatever their order: every removed name and every
	// set one. Two values for one name, or a name both set and removed, give
	// no decision. Names are matched as gateway.HeaderTransform matches them.
	//
	// A value is part of the policy: it is stored with it, shown by
	// [Decider.Explain] and to approvers. It must not be a secret; credentials
	// are attached with [ObligationCredential]. Rules that set a header whose
	// name says it holds one do not compile, and neither do rules for a header
	// the gateway never changes. That check reads names only.
	ObligationRequestHeaders = "headers.request"
	// ObligationResponseHeaders is [ObligationRequestHeaders] for the response
	// that goes to the client.
	ObligationResponseHeaders = "headers.response"
	// ObligationTLS demands how a connection is handled: {mode}, [TLSInspect]
	// or [TLSPassthrough]. Two different demands give no decision.
	ObligationTLS = "tls.mode"
	// ObligationWebSocket allows a request to upgrade to WebSocket; it takes no
	// parameters. Without it a request that the gateway sees does not upgrade.
	// A tunnel is opaque: it can carry a WebSocket without this obligation.
	// Only a grant layer may carry it: a guard layer and the emergency document
	// only restrict.
	ObligationWebSocket = "websocket.allow"
	// ObligationAudit refuses the operation when its audit record cannot be
	// written. It has no parameters.
	ObligationAudit = "audit.require"
)

// The values of the mode parameter of [ObligationTLS].
const (
	// TLSInspect demands that TLS is terminated and each request decided.
	TLSInspect = "inspect"
	// TLSPassthrough asks for an encrypted tunnel, which the gateway and the
	// other rules must both permit.
	TLSPassthrough = "passthrough"
)

// Input is what a rule sees. Its fields are the attributes of an expression:
// action, subject.id, destination.host, request.method and so on.
//
// Subject, Destination, Endpoint and Service come from the application and the
// gateway.
// Request holds what the caller sent, and is absent where the gateway cannot
// see it: for [ActionConnect], [ActionResolve] and when passthrough is checked.
// A rule that reads an absent attribute fails, which refuses. Rules that read
// request must therefore test action first:
//
//	action == "http.request" && destination.host == "api.example.com" && request.method == "GET"
//
// The operators ?. and ?? are refused on request, because they would hide that
// a rule could not see what it judges.
type Input struct {
	Action      string      `json:"action"`
	Subject     Subject     `json:"subject"`
	Destination Destination `json:"destination"`
	// Service is what [WithService] says about the destination, or "".
	Service string `json:"service"`
	// Endpoint is the name of the service endpoint of gateway/core that the
	// request came to, or "" for every other way in.
	Endpoint string   `json:"endpoint"`
	Request  *Request `json:"request,omitempty"`
}

// Subject is the identity the gateway established.
type Subject struct {
	ID         string            `json:"id"`
	Tenant     string            `json:"tenant"`
	Attributes map[string]string `json:"attributes"`
}

// Destination is where the operation goes.
type Destination struct {
	// Host is lowercase ASCII without a trailing dot, or an IP literal.
	Host string `json:"host"`
	// Port is 0 for [ActionResolve], which has none.
	Port int `json:"port"`
}

// Request is one HTTP request, as the gateway sends it upstream.
type Request struct {
	Method string `json:"method"`
	Scheme string `json:"scheme"`
	Path   string `json:"path" policy:"max=8192"`
	Query  string `json:"query" policy:"max=8192"`
	// Name and Resource are from the gateway's Classifier; Name is "" and
	// Resource empty when it does not know the request.
	Name     string            `json:"name"`
	Resource map[string]string `json:"resource"`
	// WebSocket, the attribute request.websocket, is true for a request to
	// upgrade to WebSocket. It allows nothing: an upgrade also needs
	// [ObligationWebSocket]. It is absent in a tunnel, as all of request is.
	WebSocket bool `json:"websocket"`
}

// Schema returns the schema of [Input], for tools that check policies. The
// error is that of policy.SchemaOf.
func Schema() (*policy.Schema, error) {
	return policy.SchemaOf[Input]()
}

// ObligationTypes returns the engine options that register the obligation
// types of this package, for tools that check policies. [Compile] adds them
// itself.
func ObligationTypes() []policy.Option {
	str := &policy.Schema{Type: policy.TypeString}
	required := &policy.Schema{Type: policy.TypeString, Required: true}
	number := &policy.Schema{Type: policy.TypeInt}
	flag := &policy.Schema{Type: policy.TypeBool}
	object := func(fields map[string]*policy.Schema) *policy.Schema {
		return &policy.Schema{Type: policy.TypeObject, Fields: fields}
	}
	headers := object(map[string]*policy.Schema{
		"set":    {Type: policy.TypeObject, Open: true, Items: str},
		"remove": {Type: policy.TypeList, Items: str},
	})
	maxBytes := object(map[string]*policy.Schema{"max": {Type: policy.TypeInt, Required: true}})
	return []policy.Option{
		policy.WithObligationType(ObligationRequestHeaders, headers, policy.Repeat),
		policy.WithObligationType(ObligationResponseHeaders, headers, policy.Repeat),
		policy.WithObligationType(ObligationResponseLimit, maxBytes, policy.Repeat),
		policy.WithObligationType(ObligationCredential, object(map[string]*policy.Schema{"reference": required}), policy.Single),
		policy.WithObligationType(ObligationApproval, object(map[string]*policy.Schema{
			"approvers": required, "count": number, "uses": number, "valid_for": str, "decide_in": str,
			"exclude_originator": flag, "exclude_owner": flag, "distinct_approvers": flag,
			"min_groups": number, "allow_self_approval": flag, "invalidation": str,
		}), policy.Repeat),
		policy.WithObligationType(ObligationBodyLimit, maxBytes, policy.Repeat),
		policy.WithObligationType(ObligationTLS, object(map[string]*policy.Schema{"mode": required}), policy.Single),
		policy.WithObligationType(ObligationAudit, nil, policy.Repeat),
		policy.WithObligationType(ObligationWebSocket, nil, policy.Repeat),
	}
}
