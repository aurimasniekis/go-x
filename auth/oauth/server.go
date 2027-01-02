package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/ratelimit"
)

// Server is an OAuth 2.1 authorization server for one protected resource.
// Create it with [New]; there is no useful zero value.
//
// S is the application's grant payload type, see [Grant]. A Server is
// immutable after New and safe for concurrent use when its store, hasher and
// hooks are.
type Server[S any] struct {
	st  Store[S]
	cfg config

	issuer     *url.URL
	resource   string
	scopeNames map[string]string
	static     map[string]staticClient
	fmtAccess  token.Format
	fmtRefresh token.Format
	fmtCode    token.Format
	fmtHandle  token.Format
	fmtClient  token.Format
	// fmtConfidential and fmtSecret shape the ID and the secret of a
	// confidential client registered at run time.
	fmtConfidential token.Format
	fmtSecret       token.Format
	hasher          token.Hasher
	cimd            *cimdFetcher
	// uses throttles the writes of [WithLastUse].
	uses useGuard
	// replaced throttles those of [WithRefreshRepeat] in Authenticate.
	replaced useGuard

	// backoffStore is the default ClientAuth store, kept so that Purge can
	// prune it; nil when the application supplied its own Backoff.
	backoffStore *ratelimit.MemoryStore
}

type staticClient struct {
	name   string
	uris   []string
	scopes []string
	digest [sha256.Size]byte // of the secret; zero value when public
	secret bool
}

// New returns a Server keeping its records in st. WithIssuer is required.
// It returns an error wrapping [ErrInvalidOption] for a nil store, a missing
// or malformed issuer or resource, invalid static clients, negative TTLs
// (other than [NoExpiry] as the grant TTL) or intervals, a refresh repeat
// window above [MaxRefreshRepeatWindow], a metadata User-Agent it cannot
// send, an option the store does not support, or an invalid token prefix.
func New[S any](st Store[S], opts ...Option) (*Server[S], error) {
	cfg := defaultConfig()
	for _, o := range opts {
		o(&cfg)
	}
	bad := func(format string, a ...any) (*Server[S], error) {
		return nil, fmt.Errorf("%w: %s", ErrInvalidOption, fmt.Sprintf(format, a...))
	}
	if st == nil {
		return bad("nil store")
	}
	issuer, err := parseEndpointURL(cfg.issuer)
	if err != nil {
		return bad("issuer: %v", err)
	}
	if strings.HasSuffix(issuer.Path, "/") {
		return bad("issuer must not end with a slash")
	}
	if cfg.resource == "" {
		cfg.resource = cfg.issuer
	}
	resource, ok := canonicalResource(cfg.resource)
	if !ok {
		return bad("resource must be an absolute URI without a fragment")
	}
	if cfg.authzEndpoint == "" {
		cfg.authzEndpoint = strings.TrimSuffix(issuer.String(), "/") + "/oauth/authorize"
	} else if _, err := parseEndpointURL(cfg.authzEndpoint); err != nil {
		return bad("authorization endpoint: %v", err)
	}
	for _, d := range []time.Duration{cfg.ttls.Request, cfg.ttls.Code, cfg.ttls.Access, cfg.ttls.Refresh} {
		if d < 0 {
			return bad("negative TTL")
		}
	}
	if cfg.ttls.Grant < 0 && cfg.ttls.Grant != NoExpiry {
		return bad("negative TTL")
	}
	if cfg.lastUse < 0 {
		return bad("negative last-use interval")
	}
	if cfg.refreshRepeat < 0 || cfg.refreshRepeat > MaxRefreshRepeatWindow {
		return bad("refresh repeat window must be between 0 and %s", MaxRefreshRepeatWindow)
	}
	if _, ok := st.(RefreshRepeatStore); !ok && cfg.refreshRepeat > 0 {
		return bad("WithRefreshRepeat needs a store that implements RefreshRepeatStore")
	}
	if ua := cfg.metadataUA; ua != nil && !validUserAgent(*ua) {
		return bad("metadata User-Agent must be 1 to %d bytes of printable ASCII", maxUserAgentLen)
	}
	if _, ok := st.(GrantStore[S]); !ok {
		if cfg.ttls.Grant == NoExpiry {
			return bad("NoExpiry needs a store that implements GrantStore")
		}
		if cfg.lastUse > 0 {
			return bad("WithLastUse needs a store that implements GrantStore")
		}
	}
	if cfg.maxUnused <= 0 {
		cfg.maxUnused = DefaultMaxUnusedClients
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.clientIP == nil {
		cfg.clientIP = remoteHost
	}
	s := &Server[S]{st: st, cfg: cfg, issuer: issuer, resource: resource, scopeNames: map[string]string{}}
	for _, sc := range cfg.scopes {
		if !validScopeToken(sc.Name) {
			return bad("invalid scope name")
		}
		s.scopeNames[sc.Name] = sc.Description
	}
	for kind, dst := range map[string]*token.Format{
		"at": &s.fmtAccess, "rt": &s.fmtRefresh, "ac": &s.fmtCode, "rq": &s.fmtHandle, "cl": &s.fmtClient,
		"cc": &s.fmtConfidential, "cs": &s.fmtSecret,
	} {
		f, err := token.NewFormat(cfg.prefix, kind)
		if err != nil {
			return bad("token prefix: %v", err)
		}
		*dst = f
	}
	if cfg.confidential {
		if !cfg.dcr {
			return bad("confidential clients need dynamic client registration (WithDCR)")
		}
		if _, ok := st.(ClientSecretStore); !ok {
			return bad("confidential clients need a store that implements ClientSecretStore")
		}
	}
	if cfg.managed {
		if _, ok := st.(ManagedClientStore); !ok {
			return bad("managed clients need a store that implements ManagedClientStore")
		}
		if _, ok := st.(GrantStore[S]); !ok {
			return bad("managed clients need a store that implements GrantStore")
		}
	}
	if cfg.transactor != nil {
		if _, ok := st.(TxStore[S]); !ok {
			return bad("WithTransactor needs a store that implements TxStore")
		}
	}
	if cfg.auditTx != nil && cfg.transactor == nil {
		return bad("WithAuditTx needs WithTransactor")
	}
	s.hasher = cfg.hasher
	if s.hasher == nil {
		s.hasher = token.NewSHA256("oauth")
	}
	if cfg.newClientID != nil && cfg.acceptID == nil {
		return bad("a client ID generator needs a function that accepts its IDs (WithClientIDs)")
	}
	if len(cfg.static) > 0 {
		s.static = make(map[string]staticClient, len(cfg.static))
	}
	for _, c := range cfg.static {
		if c.ID == "" || strings.Contains(c.ID, "://") || s.issuedID(c.ID) {
			return bad("static client ID %q is empty or looks like a URL or issued ID", c.ID)
		}
		if _, dup := s.static[c.ID]; dup {
			return bad("duplicate static client %q", c.ID)
		}
		if len(c.RedirectURIs) == 0 {
			return bad("static client %q has no redirect URIs", c.ID)
		}
		for _, u := range c.RedirectURIs {
			if _, err := parseRedirectURI(u, cfg.redirectHosts, cfg.localhost); err != nil {
				return bad("static client %q: %v", c.ID, err)
			}
		}
		if c.Secret != "" && len(c.Secret) < MinStaticSecretLen {
			return bad("static client %q: secret must be at least %d bytes", c.ID, MinStaticSecretLen)
		}
		sc := staticClient{name: c.Name, uris: slices.Clone(c.RedirectURIs)}
		for _, name := range c.Scopes {
			if _, ok := s.scopeNames[name]; !ok {
				return bad("static client %q: unknown scope %q", c.ID, name)
			}
		}
		sc.scopes = dedupe(c.Scopes)
		if c.Secret != "" {
			sc.secret = true
			sc.digest = sha256.Sum256([]byte(c.Secret))
		}
		s.static[c.ID] = sc
	}
	s.fillLimits()
	if cfg.cimd {
		s.cimd = newCIMDFetcher(cfg.cimdPolicy, cfg.redirectHosts, cfg.localhost, cfg.now)
		if cfg.metadataUA != nil {
			s.cimd.setUserAgent(*cfg.metadataUA)
		}
	}
	return s, nil
}

// issuedID reports whether id looks like a client ID the server issues.
func (s *Server[S]) issuedID(id string) bool {
	return s.fmtClient.Check(id) == nil || s.fmtConfidential.Check(id) == nil
}

// stored reports whether id is looked up in the store: one in the server's
// formats, or one [WithClientIDs] accepts.
func (s *Server[S]) stored(id string) bool {
	if s.issuedID(id) {
		return true
	}
	return s.cfg.acceptID != nil && id != "" && len(id) <= maxClientIDURLLen && s.cfg.acceptID(id)
}

// needsSecret reports whether the stored client c, known as id, is
// confidential. The record decides; an ID in the confidential format requires
// a secret too, so that an incomplete record never makes a client public.
func (s *Server[S]) needsSecret(id string, c Client) bool {
	return c.Confidential() || hasDigest(c) || s.fmtConfidential.Check(id) == nil
}

func hasDigest(c Client) bool { return len(c.SecretDigest) > 0 || len(c.OldSecretDigest) > 0 }

// fillLimits installs the default rate limiters for the nil ones.
func (s *Server[S]) fillLimits() {
	l := &s.cfg.limits
	clk := ratelimit.WithClock(s.cfg.now)
	if l.Register == nil {
		l.Register = ratelimit.NewBucket(0.1, 5, clk)
	}
	if l.Authorize == nil {
		// The ceiling bounds the whole endpoint: at 5/s with a burst of
		// 100 at most 100+5*600 = 3100 requests are created within one
		// request TTL, well under MemoryStore's 10000, so an attacker with
		// many addresses cannot fill the store and lock everyone out.
		l.Authorize = ratelimit.NewBucket(0.5, 30, clk, ratelimit.WithCeiling(5, 100))
	}
	if l.Token == nil {
		l.Token = ratelimit.NewBucket(1, 30, clk)
	}
	if l.Revoke == nil {
		l.Revoke = ratelimit.NewBucket(1, 30, clk)
	}
	if l.ClientAuth == nil {
		s.backoffStore = ratelimit.NewMemoryStore()
		l.ClientAuth = ratelimit.NewBackoff(s.backoffStore, clk)
	}
}

// Issuer returns the issuer identifier.
func (s *Server[S]) Issuer() string { return s.cfg.issuer }

// Resource returns the canonical resource identifier tokens are bound to.
func (s *Server[S]) Resource() string { return s.resource }

func (s *Server[S]) now() time.Time { return s.cfg.now().UTC() }

// reportError gives the cause of a failure to [WithErrorHook].
func (s *Server[S]) reportError(ctx context.Context, op string, err error) {
	if s.cfg.errorHook != nil {
		s.cfg.errorHook(ctx, op, err)
	}
}

func (s *Server[S]) emit(ctx context.Context, e Event) {
	if s.cfg.audit == nil {
		return
	}
	e.At = s.now()
	s.cfg.audit(ctx, e)
}

// allow takes a token from the bucket for ip.
func (s *Server[S]) allow(b *ratelimit.Bucket, ip string) *Error {
	if ok, after := b.Allow(ratelimit.IPKey(ip)); !ok {
		return rateLimited(after)
	}
	return nil
}

// newSecret returns a fresh raw token of format f and its digest.
func (s *Server[S]) newSecret(f token.Format) (raw string, digest []byte, err error) {
	raw, err = f.New(nil)
	if err != nil {
		return "", nil, err
	}
	digest, err = s.hasher.Digest(raw)
	return raw, digest, err
}

// lookupDigests returns every digest raw may be stored under, or nil when
// raw is not shaped like a token of format f.
func (s *Server[S]) lookupDigests(f token.Format, raw string) [][]byte {
	if f.Check(raw) != nil {
		return nil
	}
	ds, err := s.hasher.Digests(raw)
	if err != nil {
		return nil
	}
	return ds
}

// find calls get with each digest until one is found.
func find[T any](digests [][]byte, get func([]byte) (T, error)) (T, error) {
	var zero T
	lastErr := ErrNotFound
	for _, d := range digests {
		v, err := get(d)
		if err == nil {
			return v, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return zero, err
		}
		lastErr = err
	}
	return zero, lastErr
}

// generateID returns a new record ID from gen, or a random one when gen is
// nil.
func generateID(gen func() (string, error)) (string, error) {
	if gen == nil {
		return newID()
	}
	id, err := gen()
	if err != nil {
		return "", fmt.Errorf("generate ID: %w", err)
	}
	if id == "" {
		return "", reasonError("the ID generator returned an empty ID")
	}
	return id, nil
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("random: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// Purge deletes expired records from the store. Run it periodically (for
// example hourly); expired records are refused whether or not they are purged.
// Codes, tokens and grants are kept for a day past their expiry so that
// replays stay recognizable, and a [RefreshRepeatStore] keeps a repeated
// refresh token longer while one of its replacements is open. Pending
// authorization requests need no replay memory: when the store implements
// [RequestPurger] (MemoryStore does), they are removed as soon as they expire.
// Purge also prunes the default ClientAuth backoff store (not one given in
// [Limits]).
func (s *Server[S]) Purge(ctx context.Context) error {
	now := s.now()
	if rp, ok := s.st.(RequestPurger); ok {
		if err := rp.PurgeRequests(ctx, now); err != nil {
			return fmt.Errorf("oauth: purge requests: %w", err)
		}
	}
	if err := s.st.Purge(ctx, now.Add(-24*time.Hour)); err != nil {
		return fmt.Errorf("oauth: purge: %w", err)
	}
	if s.backoffStore != nil {
		s.backoffStore.Prune(now.Add(-ratelimit.DefaultDecay))
	}
	return nil
}

// Grants returns the user's grants that are not revoked, newest first, for
// a "connected applications" page.
func (s *Server[S]) Grants(ctx context.Context, userID string) ([]Grant[S], error) {
	if userID == "" {
		return nil, nil
	}
	gs, err := s.st.ListGrants(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("oauth: list grants: %w", err)
	}
	return gs, nil
}

// RevokeGrant revokes a grant of the user, and with it all its tokens. It
// returns an error wrapping [ErrNotFound] when the grant does not exist or
// belongs to another user. A grant that is already revoked is not an error
// and records no [EventRevoked]. With [WithTransactor] it runs in one
// transaction.
func (s *Server[S]) RevokeGrant(ctx context.Context, userID, grantID string) error {
	return s.atomically(ctx, "oauth.revoke_grant", func(c change[S]) error {
		return c.revokeGrant(ctx, userID, grantID)
	})
}

// RevokeGrantTx is [Server.RevokeGrant] in the caller's transaction. It
// returns [ErrTxUnsupported] when the store does not implement [TxStore], and
// the errors of RevokeGrant; on an error roll the transaction back. The audit
// event is written by [WithAuditTx] in the transaction, or given to
// [WithAudit] after the commit.
func (s *Server[S]) RevokeGrantTx(ctx context.Context, q TxQuerier, userID, grantID string) error {
	c, err := s.within(q)
	if err != nil {
		return err
	}
	return c.revokeGrant(ctx, userID, grantID)
}

func (c change[S]) revokeGrant(ctx context.Context, userID, grantID string) error {
	g, err := c.st.Grant(ctx, grantID)
	if err != nil {
		return fmt.Errorf("oauth: revoke grant: %w", err)
	}
	if userID == "" || g.UserID != userID {
		return fmt.Errorf("oauth: revoke grant: %w", ErrNotFound)
	}
	revoked, err := c.revokeOne(ctx, grantID, RevokedByUser)
	if err != nil {
		return fmt.Errorf("oauth: revoke grant: %w", err)
	}
	if !revoked || !g.RevokedAt.IsZero() {
		return nil
	}
	if err := c.changed(ctx, Event{Type: EventRevoked, ClientID: g.ClientID, UserID: userID, GrantID: g.ID, Reason: RevokedByUser}); err != nil {
		return fmt.Errorf("oauth: revoke grant: %w", err)
	}
	return nil
}

// parseEndpointURL parses an issuer or endpoint URL: https (http for
// loopback), a host, no query, fragment or user information, and a path
// without characters that mean something to a router.
func parseEndpointURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		return nil, reasonError("not a valid URL")
	}
	if u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || u.Opaque != "" {
		return nil, reasonError("must be an absolute URL without query, fragment or user information")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return nil, reasonError("http is only allowed for loopback hosts")
		}
	default:
		return nil, reasonError("must be https")
	}
	if strings.ContainsAny(u.Path, "{}") || strings.ContainsAny(raw, " \t\r\n") || !cleanPath(u.Path) {
		return nil, reasonError("unsupported path")
	}
	return u, nil
}

// cleanPath reports whether p has no empty or dot segments (a lone trailing
// slash is fine), so that it is usable in a router pattern and means the same
// to every party.
func cleanPath(p string) bool {
	t := strings.TrimSuffix(p, "/")
	return t == "" || path.Clean(t) == t
}

// canonicalResource normalizes a resource identifier: lowercase scheme and
// host, default port dropped. It rejects relative URIs and fragments.
func canonicalResource(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Fragment != "" || strings.Contains(raw, "#") || u.User != nil || u.Opaque != "" || !cleanPath(u.Path) {
		return "", false
	}
	u.Scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	u.Host = host
	return u.String(), true
}

// validScopeToken reports whether s is a valid scope token (RFC 6749
// appendix A.4).
func validScopeToken(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if b < 0x21 || b > 0x7e || b == '"' || b == '\\' {
			return false
		}
	}
	return true
}
