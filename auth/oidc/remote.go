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
	IssParamSupported     bool     `json:"authorization_response_iss_parameter_supported"`
}

// remote is the cached network state of one provider. Network fetches run
// outside mu, shared between concurrent callers (see flight), so a slow or
// dead provider never blocks callers beyond their own context.
type remote struct {
	fingerprint string
	policy      netpolicy.Policy
	http        *http.Client

	mu        sync.Mutex
	doc       *discovery
	docAt     time.Time
	docFlight *flight
	docFailAt time.Time
	docFail   error

	keys       []jose.JSONWebKey
	keysURI    string // jwks_uri the keys came from
	keysTried  string // jwks_uri of the latest fetch attempt
	keysAt     time.Time
	haveKeys   bool
	keysFlight *flight
	keysFail   error
}

// flight is one fetch in progress; callers that need the same data wait on
// done instead of fetching again.
type flight struct {
	done chan struct{}
}

// wait blocks until the flight ends or ctx is done.
func (f *flight) wait(ctx context.Context) error {
	select {
	case <-f.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("oidc: %w", ctx.Err())
	}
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
// missing or stale. Concurrent callers share one fetch and each may stop
// waiting when its context ends. A failed fetch is remembered for the
// minimum refetch interval, so a provider that is down fails fast.
func (c *Client) document(ctx context.Context, r *remote, p Provider) (*discovery, error) {
	for {
		now := c.now()
		r.mu.Lock()
		if r.doc != nil && now.Sub(r.docAt) < c.cfg.discoveryTTL {
			d := r.doc
			r.mu.Unlock()
			return d, nil
		}
		if r.docFail != nil && now.Sub(r.docFailAt) < c.cfg.minRefetch {
			err := r.docFail
			r.mu.Unlock()
			return nil, err
		}
		fl := r.docFlight
		if fl == nil {
			fl = &flight{done: make(chan struct{})}
			r.docFlight = fl
			// The fetch must not die with the first caller's context: others
			// wait on it. fetchTimeout bounds it.
			go func(fctx context.Context) {
				d, err := c.fetchDocument(fctx, r, p)
				r.mu.Lock()
				if err != nil {
					r.docFail, r.docFailAt = err, c.now()
				} else {
					r.doc, r.docAt, r.docFail = d, c.now(), nil
				}
				r.docFlight = nil
				r.mu.Unlock()
				close(fl.done)
			}(context.WithoutCancel(ctx))
		}
		r.mu.Unlock()
		if err := fl.wait(ctx); err != nil {
			return nil, err
		}
	}
}

// fetchDocument fetches and validates the discovery document.
func (c *Client) fetchDocument(ctx context.Context, r *remote, p Provider) (*discovery, error) {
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
	c.logger().DebugContext(ctx, "oidc discovery refreshed", "provider", p.ID)
	return &d, nil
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

// fetchKeys fetches and filters the provider's key set.
func (c *Client) fetchKeys(ctx context.Context, r *remote, p Provider, uri string) ([]jose.JSONWebKey, error) {
	res, err := r.policy.Fetch(ctx, r.http, uri, maxJWKSBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: key set: %w", ErrProviderUnavailable, err)
	}
	var set jose.JSONWebKeySet
	if err := json.Unmarshal(res.Body, &set); err != nil {
		return nil, fmt.Errorf("%w: key set: malformed document", ErrProviderUnavailable)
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
	c.logger().DebugContext(ctx, "oidc key set refreshed", "provider", p.ID, "keys", len(keys))
	return keys, nil
}

// keysFor returns the keys that may have signed a token with the given key
// ID. When none matches it refetches the key set, but not more often than
// the configured minimum interval; a changed jwks_uri discards the old keys
// at once. Concurrent callers share one fetch.
func (c *Client) keysFor(ctx context.Context, r *remote, p Provider, doc *discovery, kid string) ([]jose.JSONWebKey, error) {
	for attempt := range 2 {
		now := c.now()
		r.mu.Lock()
		sameSet := r.haveKeys && r.keysURI == doc.JWKSURI
		if sameSet {
			if m := matchKeys(r.keys, kid); len(m) > 0 {
				r.mu.Unlock()
				return m, nil
			}
		}
		limited := r.keysFlight == nil && r.keysTried == doc.JWKSURI && now.Sub(r.keysAt) < c.cfg.minRefetch
		if attempt == 1 || limited {
			fail := r.keysFail
			r.mu.Unlock()
			if fail != nil && !sameSet {
				return nil, fail
			}
			return nil, fmt.Errorf("%w: no key for the token", ErrTokenValidation)
		}
		fl := r.keysFlight
		if fl == nil {
			fl = &flight{done: make(chan struct{})}
			r.keysFlight = fl
			r.keysAt, r.keysTried = now, doc.JWKSURI // failures are rate limited too
			uri := doc.JWKSURI
			go func(fctx context.Context) {
				keys, err := c.fetchKeys(fctx, r, p, uri)
				r.mu.Lock()
				r.keysFail = err
				if err == nil {
					r.keys, r.keysURI, r.haveKeys = keys, uri, true
				}
				r.keysFlight = nil
				r.mu.Unlock()
				close(fl.done)
			}(context.WithoutCancel(ctx))
		}
		r.mu.Unlock()
		if err := fl.wait(ctx); err != nil {
			return nil, err
		}
		r.mu.Lock()
		fail := r.keysFail
		r.mu.Unlock()
		if fail != nil {
			return nil, fail
		}
	}
	return nil, fmt.Errorf("%w: no key for the token", ErrTokenValidation)
}

// matchKeys selects the keys for kid. A token without kid may use any key.
// A token with a kid matches the keys with that kid, or, when the set is a
// single key that has no kid, that key.
func matchKeys(keys []jose.JSONWebKey, kid string) []jose.JSONWebKey {
	var out []jose.JSONWebKey
	for i := range keys {
		if kid == "" || keys[i].KeyID == kid {
			out = append(out, keys[i])
		}
	}
	if len(out) == 0 && len(keys) == 1 && keys[0].KeyID == "" {
		return keys
	}
	return out
}
