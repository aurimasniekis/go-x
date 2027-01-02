package gateway

import (
	"context"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/aurimasniekis/go-x/audit"
)

const (
	auditTimeout = 5 * time.Second
	maxAuditPath = 1024
)

// Summary is how one flow, or one refused request, ended.
type Summary struct {
	// Operation is what was decided, without BodyDigest. It is zero, but for
	// Identity, when the request was refused before it could be normalized.
	Operation Operation
	// Status is the HTTP status sent to the client: 200 for a tunnel, 101 for
	// an upgraded connection, 0 when the connection ended before one. A
	// transparent or forwarded connection has no HTTP answer of its own; it
	// carries what a proxy client would have got.
	Status int
	// Code is "" for a flow that ran to its end: for a response, that the last
	// byte of it was handed to the client's connection without an error, or,
	// where the server marks the end later, that everything was written while
	// the client was still there and nothing had cut the flow. Otherwise it is
	// the refusal code, or why the flow was cut: "disconnected", "revoked",
	// "cut", "identity_expired", "shutting_down", "idle", "client_gone",
	// "upstream_error", "response_too_large" or "internal_error". On a
	// [Resolver] that fails, panics or exits it is "upstream_error".
	Code string
	// Sent and Received count the bytes of bodies and tunnels toward the
	// upstream and toward the client.
	Sent, Received int64
	Duration       time.Duration
}

// flowInfo is what the records of one request are made of.
type flowInfo struct {
	started  time.Time
	request  *http.Request // nil for a connection without HTTP of its own
	remote   net.Addr      // of such a connection
	hidden   bool          // its ClientHello may hide the server name
	route    *route        // of a service endpoint
	identity Identity
	op       Operation
	verdict  Verdict
	allowed  bool // the start is recorded, or need not be
	ended    bool // the end or the refusal is recorded
}

func (g *Gateway) event(info *flowInfo, action string, outcome audit.Outcome, reason string, details map[string]any) audit.Event {
	op := info.op
	e := audit.Event{
		Action:  action,
		Outcome: outcome,
		Reason:  reason,
		Actor:   audit.Actor{Kind: audit.KindService, ID: info.identity.ID},
		Meta:    audit.Meta{Via: "gateway"},
		Details: map[string]any{},
	}
	remote := ""
	switch {
	case info.request != nil:
		e.Meta.UserAgent = info.request.UserAgent()
		remote = info.request.RemoteAddr
	case info.remote != nil:
		remote = info.remote.String()
	}
	if host, _, err := net.SplitHostPort(remote); err == nil {
		if ip, err := netip.ParseAddr(host); err == nil {
			e.Meta.IP = ip
		}
	}
	if op.Entry != "" && op.Entry != EntryProxy {
		e.Details["entry"] = string(op.Entry)
	}
	if op.Endpoint != "" {
		e.Details["endpoint"] = op.Endpoint
	}
	if info.identity.Tenant != "" {
		e.Details["tenant"] = info.identity.Tenant
	}
	if op.Host != "" {
		e.Target = audit.Target{Kind: "host", ID: authority{host: op.Host, port: op.Port}.string(0)}
		e.Details["protocol"] = op.Protocol
		e.Details["flow_id"] = op.FlowID
	}
	if op.Method != "" {
		e.Details["scheme"] = op.Scheme
		e.Details["method"] = op.Method
		path := op.Path
		if len(path) > maxAuditPath {
			path = path[:maxAuditPath]
		}
		e.Details["path"] = path
	}
	if op.Name != "" {
		e.Details["operation"] = op.Name
	}
	if info.verdict.Credential != "" {
		e.Details["credential"] = info.verdict.Credential
	}
	if info.verdict.Revision != "" {
		e.Details["revision"] = info.verdict.Revision
	}
	maps.Copy(e.Details, details)
	return e
}

// record writes an event, counting one that is lost.
func (g *Gateway) record(ctx context.Context, e audit.Event) bool {
	if g.audit == nil {
		return true
	}
	// A client that leaves must not lose the record.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()
	if err := g.audit.Record(ctx, e); err != nil {
		g.auditLost.Add(1)
		g.log.Error("gateway: audit record lost", slog.String("action", e.Action), slog.Any("error", err))
		return false
	}
	return true
}

// recordStart records an allowed operation before it runs. It is false when the
// operation must not run without the record.
func (g *Gateway) recordStart(ctx context.Context, info *flowInfo) (ok bool) {
	defer func() { info.allowed = ok }()
	if g.audit == nil {
		return !info.verdict.AuditRequired && (info.verdict.Credential == "" || g.unauditedCredentials)
	}
	ok = g.record(ctx, g.event(info, "gateway.allow", audit.OutcomeSuccess, info.verdict.Reason, nil))
	return ok || info.verdict.Credential == "" && !info.verdict.AuditRequired
}

// endUnfinished records the end of a recorded start that has none, when the
// application's code panicked or exited. It is deferred.
func (g *Gateway) endUnfinished(ctx context.Context, info *flowInfo) {
	if !info.ended {
		g.recordEnd(ctx, info, Summary{Code: refuseInternal().code})
	}
}

// recordEnd records how an allowed operation ended.
func (g *Gateway) recordEnd(ctx context.Context, info *flowInfo, s Summary) {
	info.ended = true
	action, outcome := "gateway.end", audit.OutcomeSuccess
	switch s.Code {
	case "":
	case "upstream_error", "body_too_large", "address_blocked", "credential_refused", "internal_error":
		outcome = audit.OutcomeFailure
	default:
		// The gateway or the client cut it: what was already sent may have
		// taken effect, so this is not a failure of the operation.
		action = "gateway.cancel"
	}
	details := map[string]any{"status": s.Status, "sent": s.Sent, "received": s.Received}
	// Those of a connection that is inspected do not count: every request in
	// it has its own.
	if v := info.verdict; info.op.Protocol != ProtocolConnect {
		if !v.RequestHeaders.empty() {
			details["request_headers"] = v.RequestHeaders.names()
		}
		if !v.ResponseHeaders.empty() {
			details["response_headers"] = v.ResponseHeaders.names()
		}
		if v.MaxResponse != 0 {
			details["max_response"] = responseLimit(v)
		}
	}
	g.record(ctx, g.event(info, action, outcome, s.Code, details))
	g.summarize(info, s)
}

func (g *Gateway) summarize(info *flowInfo, s Summary) {
	if g.observe == nil {
		return
	}
	s.Operation = info.op
	s.Operation.Identity = info.identity
	s.Operation.BodyDigest = nil
	s.Duration = g.now().Sub(info.started)
	g.observe(s)
}

// refuse answers a request with a refusal and records it.
//
//nolint:contextcheck,nolintlint // as for deny
func (g *Gateway) refuse(w http.ResponseWriter, info *flowInfo, ref *refusal) {
	g.deny(responseFront{g, w}, info, ref)
}

// deny answers a client with a refusal and records it. Requests of unknown
// clients are not audited, so that they cannot flood the log. The record is
// written under the request's own context.
//
//nolint:contextcheck,nolintlint // contextcheck reads this, nolintlint does not see it
func (g *Gateway) deny(client front, info *flowInfo, ref *refusal) {
	info.ended = true
	// A request without a body leaves the server reading the connection: a
	// deadline would fail that read if the observer took long.
	if info.request != nil && info.request.ContentLength == 0 {
		ref.keepDeadline = true
	}
	// A flood of requests over the limit would flood the log too.
	if info.identity.ID != "" && ref.code != refuseFlows().code {
		ctx := context.Background()
		if info.request != nil {
			ctx = info.request.Context()
		}
		g.record(ctx, g.event(info, "gateway.deny", audit.OutcomeDenied, ref.code, nil))
	}
	client.write(ref)
	g.summarize(info, Summary{Status: ref.status, Code: ref.code})
}
