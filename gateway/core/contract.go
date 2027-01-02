package gateway

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/netip"
	"time"
)

// Identity is who a connection belongs to, as established by an Authenticator.
// Nothing in it comes from the client's own claims.
type Identity struct {
	ID         string            // stable, unique; the key for revocation
	Tenant     string            // isolation boundary; "" in single-tenant use
	Attributes map[string]string // trusted attributes for policy input and audit
	ExpiresAt  time.Time         // zero: no expiry
}

// Authenticator establishes the identity of a new client connection or
// request. Any error refuses it. It must not read attributes from the request
// itself. An identity with an empty ID, or one that has already expired, is
// refused too.
//
// It is called for every plain HTTP request and once for every CONNECT; the
// requests inside an inspected connection have the identity of the CONNECT.
// Implementations must be safe for concurrent use and must return when ctx
// ends.
type Authenticator interface {
	Authenticate(ctx context.Context, r *http.Request) (Identity, error)
}

// AuthenticatorFunc is a function used as an [Authenticator].
type AuthenticatorFunc func(ctx context.Context, r *http.Request) (Identity, error)

// Authenticate calls f.
func (f AuthenticatorFunc) Authenticate(ctx context.Context, r *http.Request) (Identity, error) {
	return f(ctx, r)
}

// Entry is how a client reached the gateway.
type Entry string

// The values of [Entry].
const (
	// EntryProxy is the explicit proxy: a client that was told to use the
	// gateway.
	EntryProxy Entry = "proxy"
	// EntryTransparent is a client that believes it talks to the host (see
	// [Gateway.ServeTransparent]).
	EntryTransparent Entry = "transparent"
	// EntryForward is a port with one fixed destination (see
	// [Transparent.Forwards]).
	EntryForward Entry = "forward"
	// EntryEndpoint is a request to a service endpoint (see
	// [Gateway.NewEndpointHandler]).
	EntryEndpoint Entry = "endpoint"
)

// The values of [Operation.Protocol].
const (
	// ProtocolHTTP is one HTTP request, plain or inside an inspected
	// connection.
	ProtocolHTTP = "http"
	// ProtocolConnect is the connection a CONNECT asks for, decided before
	// anything else happens with it, whether it is then inspected or becomes
	// an opaque tunnel; see [Operation.WillInspect] and [TLSMode].
	ProtocolConnect = "connect"
	// ProtocolWebSocket is a request to upgrade to WebSocket. It is decided
	// once, with the fields of a request, and only a Verdict with Upgrade
	// allows it; the messages that follow are copied and not inspected. Other
	// upgrades are refused.
	ProtocolWebSocket = "websocket"
)

// Operation is one normalized request, the only thing a Decider may judge. The
// gateway sends upstream exactly what Operation describes.
//
// A Decider, Classifier or observer must not change the maps in it.
type Operation struct {
	Identity  Identity
	Protocol  string // [ProtocolHTTP], [ProtocolConnect] or [ProtocolWebSocket]
	Host      string // lowercase ASCII, no trailing dot, or an IP literal
	Port      uint16
	Method    string            // "" for a connection
	Path      string            // as sent upstream; "" for a connection
	Query     string            // raw; "" for a connection
	Name      string            // from a Classifier, e.g. "repository.read"; "" if unknown
	Resource  map[string]string // from a Classifier
	Inspected bool              // false: method, path, body are not visible

	// WillInspect is set only on a CONNECT that cannot become a tunnel
	// because of the [TLSRequired] mode: TLS will be terminated and each
	// request inside is decided on its own, so allowing the connection allows
	// no request. When it is false, a Verdict with Passthrough makes the
	// connection a tunnel; one without it is inspected in [TLSRequired] and
	// [TLSSelective] and refused in the other modes.
	WillInspect bool
	// Entry is how the client reached the gateway.
	Entry Entry
	// Endpoint is the [Endpoint.Name] of a request whose Entry is
	// [EntryEndpoint], and "" otherwise.
	Endpoint string
	// SentUpstream says, on a re-decision, that the gateway had started to
	// send the request, or to connect the tunnel, to the upstream: a refusal
	// now may come too late to stop an effect there. It is information only.
	// It changes between the decisions of one flow, so it must not be part of
	// a digest that an approval is bound to.
	// False does not promise that nothing will be sent by the time the answer
	// is read, and it is always false on a first decision, on the further
	// decisions before anything starts and on an inspected connection itself.
	SentUpstream bool
	// Scheme is the scheme of the upstream request, "http" or "https"; ""
	// for a CONNECT.
	Scheme string
	// FlowID is unique per request, stream or tunnel, and the same on every
	// re-decision of that flow.
	FlowID string
	// BodyDigest reads at most limit bytes of the request body, returns their
	// SHA-256 and makes the gateway send exactly those bytes. A body longer
	// than limit, or than the gateway's own bound (see [WithMaxBufferedBody]),
	// is an error wrapping [ErrBodyTooLarge]. The digest of an absent body is
	// the digest of no bytes. It is nil for a CONNECT and on re-decisions,
	// and it fails once Decide has returned.
	BodyDigest func(ctx context.Context, limit int64) ([32]byte, error)
}

// Verdict is what a Decider answers. The zero Verdict refuses.
type Verdict struct {
	Allow      bool
	Reason     string // safe to show to the client and to audit
	Credential string // reference to attach; "" attaches none
	MaxBody    int64  // request body limit; 0 means the gateway default
	// Revalidate asks for the open flow to be decided again at least this
	// often. It only shortens the gateway's interval (see [WithRevalidate],
	// one minute by default): a longer value gets the gateway's, 0 or less
	// means the gateway's, and less than one second counts as one second.
	Revalidate time.Duration
	Revision   string // policy revision, for audit

	// Code is a stable, machine readable refusal code such as
	// "approval_required"; "" means the gateway's default, "denied".
	Code string
	// Details are safe to show to the client, such as an approval ID. They
	// are sent with a refusal.
	Details map[string]string
	// Passthrough, on an allowed CONNECT, permits an opaque tunnel (see
	// [TLSMode]); no tunnel exists without it. A tunnel is refused when the
	// Verdict also names a Credential, a MaxBody, a MaxResponse or a header
	// transform, which only inspection can carry out. It has no effect on a
	// request. On a CONNECT that is inspected, Credential, MaxBody,
	// KeepClientCredentials, MaxResponse and the transforms do not count:
	// every request names its own.
	Passthrough bool
	// Upgrade, on an allowed [ProtocolWebSocket] request, permits the upgrade.
	// Allow alone does not, since the messages that follow are not decided or
	// inspected: such an upgrade is refused with "upgrade_unsupported", and a
	// re-decision without Upgrade cuts the open connection. It has no effect on
	// any other operation.
	Upgrade bool
	// KeepClientCredentials forwards the client's own Authorization, Cookie
	// and other credential headers, which the gateway removes otherwise. It
	// is ignored when Credential is set.
	KeepClientCredentials bool
	// AuditRequired refuses the operation when its audit record cannot be
	// written. Set it for an operation that uses an approval. An operation
	// that names a Credential is treated this way without it.
	AuditRequired bool

	// RequestHeaders changes the headers of the request that goes upstream,
	// and ResponseHeaders those of the response that goes to the client, its
	// 101 included. A Verdict whose transforms name a header that cannot be
	// changed refuses the request (see [HeaderTransform]). Refusals of the
	// gateway itself are not changed. A re-decision with other transforms cuts
	// the flow, so they must not differ from one decision of a flow to the
	// next.
	RequestHeaders, ResponseHeaders HeaderTransform
	// MaxResponse limits the body of the response, in the bytes sent to the
	// client. The gateway decodes no content encoding, so a compressed body
	// counts as compressed; framing, headers and trailers do not count. Zero
	// sets no limit (not the strictest value: a Decider written without this
	// field stays as it was) and a negative value allows no body.
	//
	// A response whose Content-Length is over the limit is refused with
	// "response_too_large" before anything of it reaches the client. One
	// without a length is passed on up to the limit and then cut off, so that
	// the client cannot take it as complete; for an HTTP/1.0 client, which
	// could, it is refused whatever its size. Responses to HEAD and those with
	// status 204 or 304 have no body and are not limited, whatever length they
	// state. A re-decision with a lower limit than the flow runs under cuts
	// it; a higher one is not applied.
	MaxResponse int64
}

// Decider decides one operation. An error refuses the operation. It is called
// again for open flows after Gateway.Invalidate, so it must be safe to repeat:
// consume single-use approvals only when first is true.
//
// A re-decision has first false, the FlowID of the flow and a nil BodyDigest.
// It cuts the flow unless the Verdict still allows it with the same
// Credential, the same header transforms and no lower MaxResponse, for a tunnel
// still permits a tunnel, and for an upgraded connection still has Upgrade and
// neither MaxBody nor MaxResponse, which it cannot carry out. A changed MaxBody
// is not applied to any other flow that is already running.
// A flow that consumed an approval when first was true must still be refused if
// the current policy denies it.
//
// Implementations must be safe for concurrent use and must return when ctx
// ends: the gateway gives up on a call after [WithDecideTimeout] and refuses.
type Decider interface {
	Decide(ctx context.Context, op Operation, first bool) (Verdict, error)
}

// DeciderFunc is a function used as a [Decider].
type DeciderFunc func(ctx context.Context, op Operation, first bool) (Verdict, error)

// Decide calls f.
func (f DeciderFunc) Decide(ctx context.Context, op Operation, first bool) (Verdict, error) {
	return f(ctx, op, first)
}

// Credentials attaches the credential named ref to an outgoing request. It must
// refuse a request whose host the credential is not bound to. done is called
// once with the upstream status (0 for no response).
//
// Attach may change the headers and the query of out, the latter because a
// scheme may sign or authenticate in it. A change of the method, the URL's
// scheme, host or path, the Host, the body or its length refuses the request,
// so Attach must not read the body either.
//
// An implementation only adds or replaces query parameters of its own, and must
// handle a client that already sent one of that name.
//
// The scheme of out may be "http": an implementation that must not send a
// secret in clear text refuses that itself. Implementations must be safe for
// concurrent use.
type Credentials interface {
	Attach(ctx context.Context, tenant, ref string, out *http.Request) (done func(status int), err error)
}

// Classifier names the service operation behind a request. It returns ok=false
// for anything it does not know; the Decider then sees an empty Name. It must not
// guess: an unknown operation must not look like a known one.
//
// It is called once per request, not for a CONNECT. Implementations must be
// safe for concurrent use.
type Classifier interface {
	Classify(op Operation) (name string, resource map[string]string, ok bool)
}

// Certificates issues the certificates that inspected connections are
// terminated with. host is normalized as [Operation.Host] is, and tenant is the
// client's. It is called for every inspected connection, so an implementation
// should keep what it issued. An error refuses the connection. Implementations
// must be safe for concurrent use and must return when ctx ends.
//
// Whoever holds the authority's key can impersonate any site to every client
// that trusts it.
type Certificates interface {
	Certificate(ctx context.Context, tenant, host string) (*tls.Certificate, error)
}

// Resolver looks up the addresses of a host name. [*net.Resolver] implements
// it. The name it gets is fully qualified, with a trailing dot, so no search
// domain is applied to a name the Decider judged. A panic or a
// [runtime.Goexit] in it fails the request, like any failed lookup, and so does
// a context that ends while it has not returned.
//
// LookupNetIP must return when ctx ends. The gateway gives up on one that does
// not, but its goroutines stay until it returns: held lookups are outside
// [WithMaxFlows] and nothing bounds their number.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}
