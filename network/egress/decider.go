package egress

import (
	"context"
	"fmt"
	"reflect"
	"time"

	approval "github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/clock"
	credential "github.com/aurimasniekis/go-x/credential/core"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/policy/live"
)

var (
	_ gateway.Decider     = (*Decider)(nil)
	_ gateway.Credentials = (*credential.Broker)(nil) // what attaches Verdict.Credential
	_ Approvals           = (*approval.Manager)(nil)
	_ Source              = (*live.Value[*Rules])(nil)
)

// The codes of a refusing gateway.Verdict.
const (
	// CodeDenied: the rules deny the operation.
	CodeDenied = "denied"
	// CodeApprovalRequired: the operation waits for an approval. Once a
	// request is filed, Verdict.Details has its ID under [DetailApprovalID].
	CodeApprovalRequired = "approval_required"
	// CodeApprovalLimit: the requester has too many pending requests.
	CodeApprovalLimit = "approval_limit"
	// CodeApprovalUnavailable: an approval is required and cannot be handled
	// here: no approvals are configured, or too many approved operations are
	// running.
	CodeApprovalUnavailable = "approval_unavailable"
	// CodeBodyTooLarge: the operation needs an approval and its body is longer
	// than an approval covers.
	CodeBodyTooLarge = "body_too_large_to_approve"
	// CodeTLSMode: the demanded handling of TLS is not possible here.
	CodeTLSMode = "tls_mode"
	// CodeTunnel: a tunnel was asked for and a rule has to see inside.
	CodeTunnel = "tunnel_refused"
	// CodeWebSocket: no rule allows the WebSocket, or a limit on a request or
	// response body applies to it, which the messages after an upgrade cannot
	// be held to.
	CodeWebSocket = "websocket_refused"
	// CodeTransform: the rules set or remove Location, Content-Location or
	// Refresh on the response of a service endpoint, which gateway/core does
	// not carry out. It is the code the gateway uses for a transform it
	// refuses.
	CodeTransform = "transform_refused"
)

// DetailApprovalID is the key of the approval request's ID in
// gateway.Verdict.Details.
const DetailApprovalID = "approval_id"

const (
	defaultMaxApprovedBody  = 1 << 20
	defaultMaxApprovedFlows = 4096

	// defaultMaxTenantFlows keeps one tenant from taking every place.
	defaultMaxTenantFlows = 1024
)

// Source serves the current rules, refusing when it cannot vouch for them.
// *live.Value[*Rules] from policy/live is one: its maximum age, one minute by
// default, is how old the rules may be, and it states that age as an
// [AgedSource]. For a source that states none, open flows are decided again
// every second; see [Aged].
type Source interface {
	Get() (live.Snapshot[*Rules], error)
}

// Approvals is what a [Decider] needs of an *approval.Manager.
type Approvals interface {
	Request(ctx context.Context, op approval.Operation, req approval.Requirement) (approval.Request, error)
	Consume(ctx context.Context, id string, op approval.Operation, current approval.Requirement) (approval.Request, error)
	Get(ctx context.Context, id string) (approval.Request, error)
}

// Parties are the further identities an approval is bound to and may exclude.
type Parties struct {
	Executor   string // runs the operation, when that is not the identity
	Originator string // the human it is done for
	Owner      string // of the workload
}

// Decider decides the operations of a gateway from live rules, approvals and
// credential references. Make it with [New]; the zero Decider refuses
// everything. It is safe for concurrent use.
//
// What it remembers is which open flows spent an approval, in memory: after a
// restart, or in another process, such a flow is refused at its next
// re-decision.
type Decider struct {
	policies, emergency Source
	domains             func(gateway.Identity) (Source, error)
	approvals           Approvals
	mode                gateway.TLSMode
	parties             func(gateway.Identity) Parties
	service             func(host string, port uint16) string
	clock               clock.Clock
	maxBody             int64
	revalidate          time.Duration
	flows               flowMemory
}

// Option configures a [Decider].
type Option func(*Decider) error

// New returns a Decider over the rules of policies, made with [Compile], and of
// emergency, made with [CompileEmergency]. Both are required. It returns an
// error wrapping [ErrInvalidOption] for a nil source, also a nil pointer in the
// interface, an [AgedSource] whose maximum age is not positive, such as a zero
// live.Value, or a bad option.
//
// While either source refuses, is stale or has not loaded, so does the
// Decider. Give the emergency source a shorter maximum age than the other.
func New(policies, emergency Source, opts ...Option) (*Decider, error) {
	d := &Decider{
		policies: policies, emergency: emergency, clock: clock.System(), maxBody: defaultMaxApprovedBody,
		revalidate: defaultRevalidate,
		flows:      flowMemory{limit: defaultMaxApprovedFlows, tenantLimit: defaultMaxTenantFlows},
	}
	if absent(policies) || absent(emergency) {
		return nil, fmt.Errorf("%w: both rule sources are required", ErrInvalidOption)
	}
	for _, source := range []Source{policies, emergency} {
		if a, ok := source.(AgedSource); ok && a.MaxAge() <= 0 {
			return nil, fmt.Errorf("%w: a maximum age has to be positive", ErrInvalidOption)
		}
	}
	for _, opt := range opts {
		if err := opt(d); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// WithApprovals sets where approvals are filed and spent. Default: none, and an
// operation that needs one is refused. A nil value, also a nil pointer in the
// interface, is an error wrapping [ErrInvalidOption].
func WithApprovals(a Approvals) Option {
	return func(d *Decider) error {
		if a == nil || nilPointer(a) {
			return fmt.Errorf("%w: WithApprovals needs a value, not nil; leave the option out to have none", ErrInvalidOption)
		}
		d.approvals = a
		return nil
	}
}

// absent reports a source that cannot be asked: nil, or nil in the interface.
func absent(source Source) bool { return source == nil || nilPointer(source) }

// nilPointer reports a nil value that is not a nil interface.
func nilPointer(v any) bool {
	switch r := reflect.ValueOf(v); r.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Chan, reflect.Slice, reflect.Interface:
		return r.IsNil()
	default:
		return false
	}
}

// WithRevalidate sets the longest the gateway may wait before it decides an
// open flow again, which every allowing Verdict asks for. The gateway uses the
// shorter of it and gateway.WithRevalidate, whose default is one minute, so a
// longer interval has to be set on both. It is used while the age of the rules
// allows it (see [AgedSource]). Default: one minute. The least is one second.
func WithRevalidate(interval time.Duration) Option {
	return func(d *Decider) error {
		if interval < minRevalidate {
			return fmt.Errorf("%w: WithRevalidate below %s", ErrInvalidOption, minRevalidate)
		}
		d.revalidate = interval
		return nil
	}
}

// WithDomains gives identities their own rules and their own freshness, such as
// one source for each tenant with its own maximum age. An error, or a nil
// source (also a nil pointer in the interface), refuses. The emergency document stays the one given to [New].
// Default: every identity gets the rules given to New. The function must be
// safe for concurrent use.
func WithDomains(source func(gateway.Identity) (Source, error)) Option {
	return func(d *Decider) error {
		if source == nil {
			return fmt.Errorf("%w: WithDomains needs a function", ErrInvalidOption)
		}
		d.domains = source
		return nil
	}
}

// WithTLSMode tells the Decider the mode the gateway was given with
// gateway.WithTLSMode; set both to the same value. It matters for what the
// rules do not say: see the inspection guide. Default: gateway.TLSRequired.
func WithTLSMode(m gateway.TLSMode) Option {
	return func(d *Decider) error {
		if m > gateway.TLSDisabled {
			return fmt.Errorf("%w: unknown TLS mode %d", ErrInvalidOption, m)
		}
		d.mode = m
		return nil
	}
}

// WithParties sets who else an approval names: executor, originator and owner.
// They come from what the application knows about the identity, never from the
// request. Default: none. The function must be safe for concurrent use.
func WithParties(parties func(gateway.Identity) Parties) Option {
	return func(d *Decider) error {
		if parties == nil {
			return fmt.Errorf("%w: WithParties needs a function", ErrInvalidOption)
		}
		d.parties = parties
		return nil
	}
}

// WithService sets the service attribute of a destination, [Input.Service].
// Default: "". The function must be safe for concurrent use.
func WithService(name func(host string, port uint16) string) Option {
	return func(d *Decider) error {
		if name == nil {
			return fmt.Errorf("%w: WithService needs a function", ErrInvalidOption)
		}
		d.service = name
		return nil
	}
}

// WithClock sets the clock of the now variable of rules, of the memory of
// approved flows and of the revalidation interval. Default: clock.System().
// Give it the clock of the sources, whose confirmation times it is compared
// with. The freshness of rules is that of their sources and the validity of
// approvals that of their manager.
func WithClock(c clock.Clock) Option {
	return func(d *Decider) error {
		if c == nil {
			return fmt.Errorf("%w: WithClock needs a clock", ErrInvalidOption)
		}
		d.clock = c
		return nil
	}
}

// WithMaxApprovedBody sets the longest request body an approval covers. A
// longer one is refused where an approval is required. The gateway's own bound
// (gateway.WithMaxBufferedBody) applies too. Default: 1 MiB.
func WithMaxApprovedBody(n int64) Option {
	return func(d *Decider) error {
		if n <= 0 {
			return fmt.Errorf("%w: WithMaxApprovedBody needs a positive number", ErrInvalidOption)
		}
		d.maxBody = n
		return nil
	}
}

// WithMaxApprovedFlows bounds how many flows that spent an approval are
// remembered. While it is reached, no further approval is spent. A flow is
// forgotten five minutes after its last decision. Default: 4096.
//
// One tenant is also held to [WithMaxApprovedFlowsPerTenant], 1024 by default:
// where there is only one tenant, raise both.
func WithMaxApprovedFlows(n int) Option {
	return func(d *Decider) error {
		if n <= 0 {
			return fmt.Errorf("%w: WithMaxApprovedFlows needs a positive number", ErrInvalidOption)
		}
		d.flows.limit = n
		return nil
	}
}

// WithMaxApprovedFlowsPerTenant bounds how many of those flows one tenant may
// hold, so that it cannot keep the others from spending approvals. Identities
// without a tenant count as one tenant. Default: 1024.
func WithMaxApprovedFlowsPerTenant(n int) Option {
	return func(d *Decider) error {
		if n <= 0 {
			return fmt.Errorf("%w: WithMaxApprovedFlowsPerTenant needs a positive number", ErrInvalidOption)
		}
		d.flows.tenantLimit = n
		return nil
	}
}

// Decide implements gateway.Decider. A refusal by the rules is a Verdict that
// does not allow, with one of the codes of this package. An error refuses too,
// and wraps [ErrPolicyUnavailable], [ErrIndeterminate], [ErrUnsupported],
// [ErrApprovals] or the error of ctx.
//
// With first true, an operation that needs an approval files a request or
// spends an approved one; the rules are read again once the body has arrived.
// With first false nothing is filed or spent, and the operation goes on only if
// what its flow spent still satisfies the current rules.
//
// A request to upgrade to WebSocket is judged as a request, with the action
// [ActionRequest]: every layer, approval, credential and audit demand applies
// to it. Verdict.Upgrade is set only when a rule also carries
// [ObligationWebSocket] and no body limit applies; otherwise it is refused with
// [CodeWebSocket]. A re-decision that refuses makes the gateway cut the open
// connection. Rules read request.websocket to restrict upgrades alone.
//
// This is about requests the gateway sees. A tunnel is opaque and can carry a
// WebSocket without the obligation.
//
// How the client reached the gateway, Operation.Entry, changes no answer. The
// rules see the name of a service endpoint, Operation.Endpoint, and can judge by
// it. Operation.SentUpstream changes nothing and is no part of an approval.
//
// The header transforms and the response limit of the rules are in
// Verdict.RequestHeaders, ResponseHeaders and MaxResponse. Rules that do not
// change give the same ones at every decision of a flow. An approval is for
// them too: a change of any of them needs a new one. Location, Content-Location
// and Refresh cannot be transformed on a service endpoint ([CodeTransform]),
// which is refused before an approval is filed or spent. The Decider does not
// know the names given to gateway.WithCredentialHeaders: the gateway refuses a
// transform of one after an approval has been spent.
//
// An allowing Verdict sets Revalidate so that the flow is decided again when
// the first rule set goes stale, or up to a second later since that is the
// least the gateway waits, and at least every [WithRevalidate]. While the age
// of a set is not known (see [AgedSource]) that is every second.
//
// Verdict.Revision names both rule sets that were used, as the revision of the
// rules, "+" and the revision of the emergency document.
func (d *Decider) Decide(ctx context.Context, op gateway.Operation, first bool) (gateway.Verdict, error) {
	if err := ctx.Err(); err != nil {
		return gateway.Verdict{}, fmt.Errorf("egress: decide: %w", err)
	}
	return d.decide(ctx, op, first, nil)
}

// decide is Decide and, with a recorder, Explain: the latter keeps what was
// evaluated and touches no approval.
func (d *Decider) decide(ctx context.Context, op gateway.Operation, first bool, record *recorder) (gateway.Verdict, error) {
	if err := supported(op); err != nil {
		return gateway.Verdict{}, err
	}
	rules, err := d.rules(op.Identity)
	if err != nil {
		return gateway.Verdict{}, err
	}
	rules.record = record
	if record != nil {
		record.revision = rules.revision()
	}
	var verdict gateway.Verdict
	if op.Protocol == gateway.ProtocolConnect {
		verdict, err = d.connect(ctx, rules, op)
	} else {
		verdict, err = d.request(ctx, &rules, op, first)
	}
	if err != nil {
		return gateway.Verdict{}, err
	}
	if verdict.Allow {
		// What a flow of an approval asks for is the shorter of the two.
		if interval := d.revalidation(rules); verdict.Revalidate == 0 || interval < verdict.Revalidate {
			verdict.Revalidate = interval
		}
	}
	verdict.Revision = rules.revision()
	return verdict, nil
}

// supported refuses what this package does not know how to judge.
func supported(op gateway.Operation) error {
	var what string
	switch {
	case !knownEntry(op):
		what = fmt.Sprintf("entry %q", op.Entry)
	case (op.Endpoint != "") != (op.Entry == gateway.EntryEndpoint):
		what = "an endpoint name and an entry that do not match"
	case !isRequest(op) && op.Protocol != gateway.ProtocolConnect:
		what = fmt.Sprintf("protocol %q", op.Protocol)
	case op.Identity.ID == "":
		what = "no identity"
	case op.Host == "" || op.Port == 0:
		what = "no destination"
	case isRequest(op) && (!op.Inspected || op.Method == "" || op.Path == "" || op.FlowID == "" ||
		op.Scheme != "http" && op.Scheme != "https"):
		what = "incomplete request"
	case op.Protocol == gateway.ProtocolConnect && (op.Inspected || op.Method != "" || op.Path != "" || op.Query != ""):
		what = "a connection with request parts"
	default:
		return nil
	}
	return fmt.Errorf("%w: %s", ErrUnsupported, what)
}

// knownEntry reports an entry that this package judges for the protocol.
func knownEntry(op gateway.Operation) bool {
	switch op.Entry {
	case gateway.EntryProxy, gateway.EntryTransparent:
		return true
	case gateway.EntryForward:
		return op.Protocol == gateway.ProtocolConnect
	case gateway.EntryEndpoint:
		return isRequest(op)
	}
	return false
}

// isRequest reports an operation with the parts of a request.
func isRequest(op gateway.Operation) bool {
	return op.Protocol == gateway.ProtocolHTTP || op.Protocol == gateway.ProtocolWebSocket
}

// rules gets the current rules of an identity.
func (d *Decider) rules(id gateway.Identity) (current, error) {
	if d.policies == nil || d.emergency == nil {
		return current{}, fmt.Errorf("%w: no source", ErrPolicyUnavailable)
	}
	source := d.policies
	if d.domains != nil {
		var err error
		if source, err = d.domains(id); err != nil {
			return current{}, fmt.Errorf("%w: domain: %w", ErrPolicyUnavailable, err)
		}
		if absent(source) {
			return current{}, fmt.Errorf("%w: domain without a source", ErrPolicyUnavailable)
		}
	}
	get := func(source Source, emergency bool, name string) (*Rules, error) {
		snapshot, err := source.Get()
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrPolicyUnavailable, name, err)
		}
		r := snapshot.Value
		if r == nil || r.full == nil || r.emergency != emergency {
			return nil, fmt.Errorf("%w: %s: not rules of this kind", ErrPolicyUnavailable, name)
		}
		return r, nil
	}
	fresh := [2]freshness{freshnessOf(source), freshnessOf(d.emergency)}
	if a, ok := source.(AgedSource); ok && a.MaxAge() <= 0 {
		return current{}, fmt.Errorf("%w: a maximum age has to be positive", ErrPolicyUnavailable)
	}
	main, err := get(source, false, "rules")
	if err != nil {
		return current{}, err
	}
	emergency, err := get(d.emergency, true, "emergency document")
	if err != nil {
		return current{}, err
	}
	return current{main: main, emergency: emergency, fresh: fresh}, nil
}

// input is what the rules see of a destination.
func (d *Decider) input(action string, id gateway.Identity, host string, port uint16) Input {
	in := Input{
		Action:      action,
		Subject:     Subject{ID: id.ID, Tenant: id.Tenant, Attributes: id.Attributes},
		Destination: Destination{Host: host, Port: int(port)},
	}
	if d.service != nil {
		in.Service = d.service(host, port)
	}
	return in
}

func refuse(code, reason string) gateway.Verdict {
	return gateway.Verdict{Code: code, Reason: reason}
}

// denied is the refusal of a ruling that denies.
func denied(r ruling) gateway.Verdict {
	reason := r.reason
	if reason == "" {
		reason = "denied by policy"
	}
	return refuse(CodeDenied, reason)
}

// revalidateApproved keeps the re-decisions of an approved flow well inside the
// time it is remembered.
const revalidateApproved = time.Minute
