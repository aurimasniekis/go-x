package oidc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/aurimasniekis/go-x/netpolicy"
)

const (
	maxDiscoveryBytes = 1 << 20
	maxJWKSBytes      = 1 << 20
	fetchTimeout      = 15 * time.Second
	maxKeys           = 64
)

// discovery is the part of the provider metadata the client uses.
type discovery struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	EndSessionEndpoint    string   `json:"end_session_endpoint"`
	SigningAlgs           []string `json:"id_token_signing_alg_values_supported"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	TokenAuthMethods      []string `json:"token_endpoint_auth_methods_supported"`
}

// remote is the cached network state of one provider.
type remote struct {
	fingerprint string
	policy      netpolicy.Policy
	http        *http.Client

	mu       sync.Mutex
	doc      *discovery
	docAt    time.Time
	keys     []jose.JSONWebKey
	keysAt   time.Time
	haveKeys bool
}

// remoteFor returns the cached remote for p, rebuilding it when the
// provider's configuration changed.
func (c *Client) remoteFor(p Provider) (*remote, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	fp := p.fingerprint()
	if r, ok := c.remotes[p.ID]; ok && r.fingerprint == fp {
		return r, nil
	}
	pol := c.cfg.policy
	if p.AllowPrivateNetwork {
		pol.AllowPrivate = true
	}
	roots, err := p.roots()
	if err != nil {
		return nil, err
	}
	pol.ExtraRoots = append(slices.Clone(pol.ExtraRoots), roots...)
	r := &remote{fingerprint: fp, policy: pol, http: pol.Client(fetchTimeout)}
	if old, ok := c.remotes[p.ID]; ok {
		old.http.CloseIdleConnections()
	}
	c.remotes[p.ID] = r
	return r, nil
}

// document returns the provider's discovery document, fetching it when
// missing or stale. The caller holds r.mu.
func (c *Client) document(ctx context.Context, r *remote, p Provider) (*discovery, error) {
	now := c.now()
	if r.doc != nil && now.Sub(r.docAt) < c.cfg.discoveryTTL {
		return r.doc, nil
	}
	issuer, err := url.Parse(p.Issuer)
	if err != nil {
		return nil, fmt.Errorf("%w: bad issuer", ErrInvalidProvider)
	}
	if err := r.policy.CheckURL(issuer); err != nil {
		return nil, fmt.Errorf("%w: issuer: %w", ErrProviderUnavailable, err)
	}
	wellKnown := strings.TrimRight(p.Issuer, "/") + "/.well-known/openid-configuration"
	res, err := r.policy.Fetch(ctx, r.http, wellKnown, maxDiscoveryBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: discovery: %w", ErrProviderUnavailable, err)
	}
	var d discovery
	if err := json.Unmarshal(res.Body, &d); err != nil {
		return nil, fmt.Errorf("%w: discovery: malformed document", ErrProviderUnavailable)
	}
	if err := c.checkDocument(r, p, issuer, &d); err != nil {
		return nil, fmt.Errorf("%w: discovery: %w", ErrProviderUnavailable, err)
	}
	r.doc, r.docAt = &d, now
	c.logger().DebugContext(ctx, "oidc discovery refreshed", "provider", p.ID)
	return r.doc, nil
}

func (c *Client) checkDocument(r *remote, p Provider, issuer *url.URL, d *discovery) error {
	if d.Issuer != p.Issuer {
		return fmt.Errorf("%w: issuer mismatch", errDocument)
	}
	for _, e := range []struct{ name, raw string }{
		{"authorization_endpoint", d.AuthorizationEndpoint},
		{"token_endpoint", d.TokenEndpoint},
		{"jwks_uri", d.JWKSURI},
		{"end_session_endpoint", d.EndSessionEndpoint},
	} {
		if e.raw == "" {
			if e.name == "end_session_endpoint" {
				continue
			}
			return fmt.Errorf("%w: missing %s", errDocument, e.name)
		}
		u, err := url.Parse(e.raw)
		if err != nil {
			return fmt.Errorf("%w: %s is not a url", errDocument, e.name)
		}
		if err := r.policy.CheckURL(u); err != nil {
			return fmt.Errorf("%s: %w", e.name, err)
		}
		if !p.AllowCrossSiteEndpoints && !netpolicy.SameSite(issuer, u, c.cfg.psl) {
			return fmt.Errorf("%w: %s is not on the issuer's site", errDocument, e.name)
		}
	}
	if len(d.SigningAlgs) > 0 && !slices.ContainsFunc(d.SigningAlgs, func(a string) bool {
		return slices.Contains(c.cfg.algs, a)
	}) {
		return fmt.Errorf("%w: no acceptable signing algorithm advertised", errDocument)
	}
	if len(d.CodeChallengeMethods) > 0 && !slices.Contains(d.CodeChallengeMethods, "S256") {
		return fmt.Errorf("%w: S256 code challenge not supported", errDocument)
	}
	return nil
}

// fetchKeys replaces the cached key set. The caller holds r.mu.
func (c *Client) fetchKeys(ctx context.Context, r *remote, p Provider, doc *discovery) error {
	r.keysAt = c.now()
	res, err := r.policy.Fetch(ctx, r.http, doc.JWKSURI, maxJWKSBytes)
	if err != nil {
		return fmt.Errorf("%w: key set: %w", ErrProviderUnavailable, err)
	}
	var set jose.JSONWebKeySet
	if err := json.Unmarshal(res.Body, &set); err != nil {
		return fmt.Errorf("%w: key set: malformed document", ErrProviderUnavailable)
	}
	var keys []jose.JSONWebKey
	for i := range set.Keys {
		k := &set.Keys[i]
		if !k.Valid() || !k.IsPublic() || (k.Use != "" && k.Use != "sig") {
			continue
		}
		if len(keys) < maxKeys {
			keys = append(keys, *k)
		}
	}
	r.keys, r.haveKeys = keys, true
	c.logger().DebugContext(ctx, "oidc key set refreshed", "provider", p.ID, "keys", len(keys))
	return nil
}

// keysFor returns the keys that may have signed a token with the given key
// ID. When none matches it refetches the key set, but not more often than
// the configured minimum interval.
func (c *Client) keysFor(ctx context.Context, r *remote, p Provider, doc *discovery, kid string) ([]jose.JSONWebKey, error) {
	if !r.haveKeys {
		if err := c.fetchKeys(ctx, r, p, doc); err != nil {
			return nil, err
		}
	}
	if m := matchKeys(r.keys, kid); len(m) > 0 {
		return m, nil
	}
	if c.now().Sub(r.keysAt) >= c.cfg.minRefetch {
		if err := c.fetchKeys(ctx, r, p, doc); err != nil {
			return nil, err
		}
		if m := matchKeys(r.keys, kid); len(m) > 0 {
			return m, nil
		}
	}
	return nil, fmt.Errorf("%w: no key for the token", ErrTokenValidation)
}

func matchKeys(keys []jose.JSONWebKey, kid string) []jose.JSONWebKey {
	var out []jose.JSONWebKey
	for i := range keys {
		if kid == "" || keys[i].KeyID == kid {
			out = append(out, keys[i])
		}
	}
	return out
}
