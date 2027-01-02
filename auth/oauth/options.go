package oauth

import (
	"context"
	"net/http"
	"net/netip"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/ratelimit"
)

// Defaults of a [Server].
const (
	DefaultRequestTTL = 10 * time.Minute
	DefaultCodeTTL    = 60 * time.Second
	DefaultAccessTTL  = time.Hour
	DefaultRefreshTTL = 30 * 24 * time.Hour
	DefaultGrantTTL   = 180 * 24 * time.Hour
	// DefaultMaxUnusedClients is the cap on registered clients that no
	// user has approved yet; see [WithDCR].
	DefaultMaxUnusedClients = 500
	// DefaultTokenPrefix is the application part of token formats.
	DefaultTokenPrefix = "oauth"
)

// ScopeInfo describes one scope for the consent page and the metadata.
type ScopeInfo struct {
	// Name is the scope token, without spaces, quotes or backslashes.
	Name string
	// Description is shown to the user on the consent page.
	Description string
}

// TTLs are the lifetimes of the server's artifacts. Zero fields keep their
// defaults.
type TTLs struct {
	// Request is how long a user has to decide (default 10 minutes).
	Request time.Duration
	// Code is the life of an authorization code (default 60 seconds).
	Code time.Duration
	// Access is the life of an access token (default 1 hour).
	Access time.Duration
	// Refresh is the life of a refresh token, renewed on each rotation
	// (default 30 days).
	Refresh time.Duration
	// Grant is the absolute life of a grant (default 180 days), or
	// [NoExpiry] for grants without an end date.
	Grant time.Duration
}

// MinStaticSecretLen is the shortest static client secret [New] accepts, in
// bytes.
const MinStaticSecretLen = 32

// StaticClient is a client configured by the operator instead of registered
// dynamically. Static clients are off unless [WithStaticClients] is used.
type StaticClient struct {
	// ID is the client_id. It must not look like a URL or like a
	// dynamically issued ID. It takes precedence over a stored client with
	// the same ID, see [WithClientIDs].
	ID string
	// Name is shown on the consent page.
	Name string
	// RedirectURIs are matched exactly (loopback ports excepted).
	RedirectURIs []string
	// Secret makes the client confidential: it must authenticate with it
	// at the token endpoint (client_secret_basic or client_secret_post).
	// Only a digest is kept in memory. Empty means a public client. A
	// secret shorter than [MinStaticSecretLen] bytes is refused by [New]:
	// generate it from a CSPRNG, not by hand.
	Secret string
	// Scopes are the scopes the client may request, each known to the
	// server; empty means every scope. Changing them does not affect
	// existing grants. See [Client.Scopes].
	Scopes []string
}

// Limits are the rate limiters of the protocol endpoints, keyed by client
// address (IPv6 per /64, see [ratelimit.IPKey]). A nil field keeps its default.
type Limits struct {
	// Register limits dynamic client registration.
	Register *ratelimit.Bucket
	// Authorize limits authorization requests, including the fetching of
	// client metadata documents.
	Authorize *ratelimit.Bucket
	// Token limits token endpoint requests.
	Token *ratelimit.Bucket
	// Revoke limits revocation requests.
	Revoke *ratelimit.Bucket
	// ClientAuth throttles failed client secrets (static and registered
	// confidential clients) with persistent exponential backoff, under a key
	// for the client and one for the address; see [WithClientAuthPerAddress].
	ClientAuth *ratelimit.Backoff
}

// EventType says what an [Event] reports.
type EventType string

// Event types.
const (
	EventClientRegistered EventType = "client_registered"
	EventClientEvicted    EventType = "client_evicted"
	// EventClientCreated, EventClientUpdated and EventClientDeleted report
	// the management of clients, see [WithManagedClients].
	EventClientCreated EventType = "client_created"
	EventClientUpdated EventType = "client_updated"
	EventClientDeleted EventType = "client_deleted"
	// EventClientSecretRotated reports [Server.RotateClientSecret].
	EventClientSecretRotated EventType = "client_secret_rotated"
	EventAuthorize           EventType = "authorize"
	EventApproved            EventType = "approved"
	EventDenied              EventType = "denied"
	EventTokenIssued         EventType = "token_issued"
	EventTokenRefreshed      EventType = "token_refreshed"
	EventRejected            EventType = "rejected"
	// EventRefreshRepeated reports a used refresh token accepted again, see
	// [WithRefreshRepeat]. It comes instead of [EventTokenRefreshed].
	EventRefreshRepeated EventType = "refresh_repeated"
	EventReuseDetected   EventType = "reuse_detected"
	EventRevoked         EventType = "revoked"
)

// Event is what the audit hook receives. It holds no tokens, codes,
// secrets or digests.
type Event struct {
	Type EventType
	At   time.Time
	// ClientID, UserID and GrantID identify what the event is about,
	// when known.
	ClientID string
	UserID   string
	GrantID  string
	// IP is the client address given to the server method, if any.
	IP string
	// Reason is the OAuth error code or a short word for rejections and
	// reuse. For [EventReuseDetected] it is "code" for a replayed code,
	// "refresh" for a used refresh token, and "repeated_refresh" for a
	// second refresh token of one rotation (see [WithRefreshRepeat]).
	Reason string
	// Age is, for [EventRefreshRepeated] and for a reused refresh token
	// (reason "refresh"), the time since that token was first used, and
	// zero otherwise. Without [WithRefreshRepeat] it is also zero when
	// the request lost the race to the first use.
	Age time.Duration
}

type config struct {
	issuer        string
	resource      string
	authzEndpoint string
	scopes        []ScopeInfo
	ttls          TTLs
	ignoreUnknown bool
	lastUse       time.Duration
	dcr           bool
	maxUnused     int
	confidential  bool
	managed       bool
	localhost     bool
	cimd          bool
	cimdPolicy    netpolicy.Policy
	static        []StaticClient
	redirectHosts []string
	acceptID      func(string) bool
	newClientID   func() (string, error)
	newGrantID    func() (string, error)
	newTokenID    func() (string, error)
	authByAddress bool
	limits        Limits
	now           func() time.Time
	audit         func(context.Context, Event)
	auditTx       func(context.Context, TxQuerier, Event) error
	transactor    TxFunc
	prefix        string
	hasher        token.Hasher
	clientIP      func(*http.Request) string
	refreshRepeat time.Duration
	// metadataUA is nil unless WithMetadataUserAgent was given.
	metadataUA *string
	errorHook  func(context.Context, string, error)
}

// Option configures [New].
type Option func(*config)

// WithIssuer sets the issuer identifier: the https URL of the
// authorization server, without query or fragment (an http URL is accepted
// for loopback hosts). It is required. The endpoint paths are relative to it.
func WithIssuer(issuer string) Option { return func(c *config) { c.issuer = issuer } }

// WithResource sets the one protected resource (RFC 8707 audience) the
// server issues tokens for, normally the MCP endpoint URL. Tokens are bound
// to it and [Server.Authenticate] refuses tokens for any other. Default: the
// issuer.
func WithResource(resource string) Option { return func(c *config) { c.resource = resource } }

// WithAuthorizationEndpoint sets the URL of the application's authorization
// page, advertised in the metadata. Default: the issuer plus "/oauth/authorize".
func WithAuthorizationEndpoint(u string) Option { return func(c *config) { c.authzEndpoint = u } }

// WithScopes sets the scopes the server knows. Requests for other scopes are
// refused. Without it, no scopes exist and requests carrying a scope are
// refused.
func WithScopes(scopes []ScopeInfo) Option {
	return func(c *config) { c.scopes = append([]ScopeInfo(nil), scopes...) }
}

// WithIgnoreUnknownScopes drops scopes the server does not know, and scopes
// outside the client's own list (see [Client.Scopes]), from authorization and
// registration requests instead of refusing them; a refresh drops the unknown
// ones. A client limited to a list, all of whose scopes were dropped, asks for
// its whole list; for other clients it is as if no scope was sent.
func WithIgnoreUnknownScopes() Option { return func(c *config) { c.ignoreUnknown = true } }

// WithLastUse also records [Grant.LastUsedAt] in [Server.Authenticate], at
// most once per grant and interval (in one process). It adds a store write to
// API calls, made outside any transaction; a failed write does not fail the
// call. Without it, use is recorded on code exchange and refresh only. It
// needs a store that implements [GrantStore], or [New] fails; zero leaves it
// off.
func WithLastUse(every time.Duration) Option { return func(c *config) { c.lastUse = every } }

// WithTTLs overrides lifetimes; zero fields keep their defaults.
func WithTTLs(t TTLs) Option {
	return func(c *config) {
		if t.Request != 0 {
			c.ttls.Request = t.Request
		}
		if t.Code != 0 {
			c.ttls.Code = t.Code
		}
		if t.Access != 0 {
			c.ttls.Access = t.Access
		}
		if t.Refresh != 0 {
			c.ttls.Refresh = t.Refresh
		}
		if t.Grant != 0 {
			c.ttls.Grant = t.Grant
		}
	}
}

// WithDCR enables dynamic client registration (RFC 7591) for public clients
// (and, with [WithConfidentialClients], confidential ones).
// At most maxUnused registered clients that no user has approved are kept:
// registering more evicts the oldest unused ones. maxUnused <= 0 means
// [DefaultMaxUnusedClients]. Registration is off by default.
func WithDCR(maxUnused int) Option {
	return func(c *config) {
		c.dcr = true
		c.maxUnused = maxUnused
	}
}

// WithClientIDs admits client IDs in the application's own format, for
// example those of clients moved over from another server.
//
// accept reports whether a client_id may belong to a stored client, and so
// is looked up with [Store.Client]; IDs in the server's own formats are reserved
// and never depend on it. It gets untrusted input of 1 to 1024 bytes, must be
// safe for concurrent use and must keep accepting an ID for as long as the
// client has grants: the token endpoint treats an ID that is not looked up as a
// public client. An accepted ID without a record gets no tokens. Whether a
// stored client is confidential comes from its record, see
// [Client.Confidential].
//
// Static clients take precedence. accept must not admit URL IDs that are meant
// to be metadata document clients (unless [WithoutMetadataDocuments]): those
// have no record, so their token requests would be refused, and a confidential
// record under such an ID is asked for its secret although authorization uses
// the document.
//
// newID, when not nil, makes the IDs of the clients [Server.CreateClient]
// creates (self-registered clients keep the server's format). It must be safe
// for concurrent use and never repeat an ID. An ID that is empty, longer than
// 1024 bytes, not printable, not accepted by accept, in one of the server's
// formats, that of a static client, or a URL while metadata documents are on makes CreateClient fail with
// [ErrInvalidOption].
//
// [New] fails when newID is given without accept. By default only the
// server's own formats are looked up and used.
func WithClientIDs(accept func(id string) bool, newID func() (string, error)) Option {
	return func(c *config) {
		c.acceptID = accept
		c.newClientID = newID
	}
}

// WithGrantIDs sets the generator of [Grant.ID]. It must be safe for
// concurrent use and never repeat an ID. A decision looks the ID up first and
// fails if a grant has it, but two decisions running at once with the same ID
// can both pass that check: one grant then replaces the other, and the first
// user's code and tokens act as the second user. (A transactor that serializes
// write transactions, as SQLite does, closes that race.) An error or an empty
// ID fails the decision. Default: 22 random base64url characters.
func WithGrantIDs(newID func() (string, error)) Option {
	return func(c *config) { c.newGrantID = newID }
}

// WithTokenIDs sets the generator of [TokenRecord.ID], the record's name in
// the store, not the token itself. It must be safe for concurrent use and
// never repeat an ID. A repeat is not detected. Refresh rotation marks tokens
// used by this ID, and [WithRefreshRepeat] links a new pair to the token it
// replaces by it, so a used refresh token may be accepted again before the
// reuse is noticed; a store that keeps IDs unique may instead replace the
// earlier token's record, which then stops working. An error or an empty ID
// fails the token request.
// Default: 22 random base64url characters.
func WithTokenIDs(newID func() (string, error)) Option {
	return func(c *config) { c.newTokenID = newID }
}

// WithClientAuthPerAddress counts failed client secrets per client and
// address together instead of per client, so that someone who knows a client
// ID cannot lock the real client out from another address. Failures still
// count per address too, across clients. The trade-off: guesses at one client
// spread over many addresses are no longer slowed down as a whole, which is
// safe for the 256-bit secrets the server generates but not for guessable
// static or imported ones. Off by default.
func WithClientAuthPerAddress() Option { return func(c *config) { c.authByAddress = true } }

// WithConfidentialClients lets clients registered at run time ask for a
// secret, with token_endpoint_auth_method client_secret_basic or
// client_secret_post. It is off by default: anyone can register, so the
// secret does not show who the client is; it binds codes and tokens to
// whoever holds it, in addition to PKCE. It needs [WithDCR] and a store that
// implements [ClientSecretStore], or [New] fails.
//
// The server generates the secret, returns it once and stores only its
// digest. A client that names no method stays public, unlike the
// client_secret_basic default of RFC 7591. Turning the option off again stops
// new confidential registrations; existing clients still have to
// authenticate.
func WithConfidentialClients() Option { return func(c *config) { c.confidential = true } }

// WithManagedClients turns on clients the application manages with
// [Server.CreateClient], [Server.UpdateClient] and [Server.DeleteClient]:
// vetted by the operator, never evicted, public or confidential. It does not
// need [WithDCR]; without it /oauth/register stays off and clients that
// registered earlier stay unknown. It needs a store that implements
// [ManagedClientStore] and [GrantStore], or [New] fails; confidential managed
// clients also need [ClientSecretStore]. Off by default.
func WithManagedClients() Option { return func(c *config) { c.managed = true } }

// WithLocalhostRedirects also accepts redirect URIs of the form
// "http://localhost[:port]/path", for clients that cannot use a loopback IP
// literal. A registered localhost URI matches a request with any port (with
// or without a registered port) and the same path and query; it does not
// match 127.0.0.1 or [::1], nor they it.
//
// It is off by default because RFC 8252 section 8.3 advises against
// localhost: the name is resolved on the user's machine, where a hosts file,
// DNS setup or a listener on another address family can send the
// authorization code somewhere else than the client. PKCE still keeps a
// stolen code from being exchanged by someone without the verifier.
func WithLocalhostRedirects() Option { return func(c *config) { c.localhost = true } }

// WithMetadataDocuments sets the netpolicy policy used to fetch client ID
// metadata documents. Metadata documents are on by default under the zero
// policy: https only, public addresses only. Use it to allow a private
// network in development and tests. Fetched documents (and failures) are
// cached in memory for a few minutes and at most 8 are fetched at once; see
// the clients guide.
func WithMetadataDocuments(p netpolicy.Policy) Option {
	return func(c *config) {
		c.cimd = true
		c.cimdPolicy = p
	}
}

// WithoutMetadataDocuments turns client ID metadata documents off: a
// client_id that is a URL is then unknown.
func WithoutMetadataDocuments() Option { return func(c *config) { c.cimd = false } }

// WithStaticClients adds operator-configured clients. They are off by
// default.
func WithStaticClients(clients ...StaticClient) Option {
	return func(c *config) { c.static = append(c.static, clients...) }
}

// WithRefreshRepeat accepts a used refresh token again, for clients that
// repeat one: after a lost response, or with parallel requests. Zero, the
// default, is off: a used refresh token revokes the grant. [New] fails for a
// negative window, one above [MaxRefreshRepeatWindow], or a positive one with
// a store that does not implement [RefreshRepeatStore].
//
// A used refresh token is accepted again while nobody has used what replaced
// it, for at most window after its rotation (and never longer than the
// refresh TTL, nor past the token's own expiry). "Used" means that an access
// token from the replacement was accepted by [Server.Authenticate], or that a
// replacement refresh token was exchanged. For [RefreshRepeatOverlap] after
// the rotation it is also accepted although a replacement access token was
// used, but never once a replacement refresh token was exchanged. A repeat
// gets a new pair beside the earlier ones, at most [RefreshRepeatLimit] per
// rotation. Its refresh token's TTL counts from the first rotation, so it ends
// when the first one's does. The TTL is the one in force at the repeat: if it
// was raised in between, that token ends later than the first one's, though
// never past the grant. Of the refresh tokens of one rotation one can be
// exchanged: presenting another one later revokes the grant. Access tokens
// already handed out work until they expire or the grant is revoked.
//
// Every other repeat revokes the grant. One exception: a repeat that the limit
// stands against within [RefreshRepeatOverlap] of the rotation, as in a burst
// of parallel requests, is refused and the grant kept. Later than that, a
// repeat over the limit is a reuse like any other.
//
// The price: whoever holds a used refresh token can get a pair of their own
// while it is accepted, and that is noticed only when the second refresh
// token of the rotation is exchanged. Every process that serves the token
// endpoint or calls Authenticate on the same store must use the same window.
// See the setup guide and the threat model.
func WithRefreshRepeat(window time.Duration) Option {
	return func(c *config) { c.refreshRepeat = window }
}

// maxUserAgentLen is the longest value [WithMetadataUserAgent] accepts, in
// bytes.
const maxUserAgentLen = 256

// WithMetadataUserAgent sets the User-Agent header of requests for client ID
// metadata documents. Without it, Go's default is sent. [New] fails for an
// empty value, one over 256 bytes, or one with anything but printable ASCII.
// The value goes to any server a client ID names: put no secret or internal
// name in it.
func WithMetadataUserAgent(ua string) Option { return func(c *config) { c.metadataUA = &ua } }

// WithErrorHook sets a hook that receives the causes of failures the caller
// does not get. [Server.Handler] calls it once for each server_error it
// answers, with op "token", "revoke" or "register" and the [Error.Unwrap]
// value; [Server.Authenticate] calls it with "mark_replacement_used" (see
// [WithRefreshRepeat]). [Server.Token] and the other methods do not call it:
// their callers get the cause from Unwrap.
//
// It runs synchronously, outside any transaction, must not block and must be
// safe for concurrent use. The server adds no token, code, secret or digest
// to these errors, but passes the text of errors from the application's store
// and hooks on as it is. A nil hook, the default, drops the causes.
func WithErrorHook(hook func(ctx context.Context, op string, err error)) Option {
	return func(c *config) { c.errorHook = hook }
}

// WithRedirectHosts restricts the hosts of https redirect URIs to the listed
// ones. An entry is a host name, or "*.example.com" for any subdomain of
// example.com. Loopback and private-use scheme URIs are not affected.
// Default: any host.
func WithRedirectHosts(hosts ...string) Option {
	return func(c *config) { c.redirectHosts = append([]string(nil), hosts...) }
}

// WithLimits replaces the default rate limiters; see [Limits].
func WithLimits(l Limits) Option { return func(c *config) { c.limits = l } }

// WithClock sets the time source. Default: time.Now.
func WithClock(now func() time.Time) Option { return func(c *config) { c.now = now } }

// WithTransactor makes the server open the transaction itself: [Server.Decide],
// [Server.DecideWith], [Server.Token], [Server.Revoke], [Server.RevokeGrant],
// [Server.RevokeGrants], [Server.RotateClientSecret], [Server.CreateClient],
// [Server.UpdateClient], [Server.DeleteClient] and [Server.Register], and so
// also [Server.Handler], each run their writes in one call of run. It needs a store
// that implements [TxStore], or [New] fails. Without it those methods write
// step by step, as separate store calls.
//
// With it, these methods must not be called inside another write
// transaction (with one writer connection they would wait for themselves):
// use the Tx methods there. Rate limits, client authentication and its
// backoff stay outside the transaction, and malformed or unknown codes,
// tokens and consent handles are refused without opening one.
//
// [WithAudit] then receives the events of a change after the commit.
func WithTransactor(run TxFunc) Option { return func(c *config) { c.transactor = run } }

// WithAuditTx sets a hook that writes the audit entry of a change in the
// change's own transaction, through q; its error rolls the change back. It
// receives the events of stored changes: client registered, evicted,
// created, updated and deleted, client secret rotated, approved, denied, token issued and refreshed,
// refresh repeated, reuse detected and revoked. Those are then not given to [WithAudit], which still
// receives the events without a change (authorize, rejected).
//
// It runs in the Tx methods too, with the caller's q. It may run again for
// the same event when the transaction is retried; only the committed entry
// stays. It must write through q only and must not call the server.
// It needs [WithTransactor], or [New] fails: otherwise the plain methods
// would go unaudited.
//
// The one exception is [EventReuseDetected]: a failing hook does not roll back
// the revocation that follows a reused code or refresh token. The revocation
// commits without the entry and the request answers server_error (see
// [Server.Token]), so log the hook's own errors. Anything the hook wrote
// before failing commits too. On a database where a failed statement aborts
// the transaction, a hook used with [Server.TokenTx] must isolate its
// statements with a savepoint, or the caller's commit fails and the
// revocation is lost.
func WithAuditTx(hook func(ctx context.Context, q TxQuerier, e Event) error) Option {
	return func(c *config) { c.auditTx = hook }
}

// WithAudit sets a hook called synchronously for each [Event]. It must not
// block. Events of a change made in a transaction are delivered after the
// commit, and not at all when [WithAuditTx] takes them or the transaction
// rolls back.
func WithAudit(hook func(ctx context.Context, e Event)) Option {
	return func(c *config) { c.audit = hook }
}

// WithTokenPrefix sets the application part of the token formats
// "<app>_<kind>_<43 base64url>". Default: [DefaultTokenPrefix].
func WithTokenPrefix(app string) Option { return func(c *config) { c.prefix = app } }

// WithHasher sets the digest function for stored tokens, codes and request
// handles, for example a keyed [token.NewHMAC]. Default: unkeyed SHA-256.
func WithHasher(h token.Hasher) Option { return func(c *config) { c.hasher = h } }

// WithClientIP sets how [Server.Handler] finds the client address of a
// request. Default: the host of RemoteAddr. Behind a reverse proxy, return
// the address your trusted proxy setup established.
func WithClientIP(f func(*http.Request) string) Option { return func(c *config) { c.clientIP = f } }

func defaultConfig() config {
	return config{
		ttls: TTLs{
			Request: DefaultRequestTTL, Code: DefaultCodeTTL, Access: DefaultAccessTTL,
			Refresh: DefaultRefreshTTL, Grant: DefaultGrantTTL,
		},
		cimd:   true,
		now:    time.Now,
		prefix: DefaultTokenPrefix,
	}
}

func remoteHost(r *http.Request) string {
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		return ap.Addr().String()
	}
	return r.RemoteAddr
}
