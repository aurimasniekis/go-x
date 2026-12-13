package oidc

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
)

// Provider is the configuration of one OpenID Connect provider. Keep it in
// your own storage; the client reads it on every call and caches discovery
// per [Provider.ID] and [Provider.Version].
//
// A Provider is a plain value, safe to copy and to share between goroutines
// while its fields and slices are not changed. Its String, GoString and
// LogValue methods hide ClientSecret.
type Provider struct {
	// ID identifies the provider in your application and in flow state. It
	// is required.
	ID string
	// Issuer is the provider's issuer URL, exactly as it appears in the
	// iss claim. It is required: https, or http only where the client's
	// network policy allows it.
	Issuer string
	// ClientID is the client identifier registered with the provider. It is
	// required.
	ClientID string
	// ClientSecret is the client secret; empty for a public client.
	ClientSecret string
	// Scopes are the scopes to request. "openid" is always added. Default:
	// email and profile.
	Scopes []string
	// ACRValues are the authentication context class references to request
	// (acr_values) and to require in the ID token on every flow: the acr
	// claim must be one of them or [Client.Callback] returns
	// [ErrStepUpFailed]. Set it only for providers that return acr.
	// Default: none.
	ACRValues []string
	// GroupsClaim names the claim holding the user's groups. It may be a
	// nested path with dots ("realm_access.roles") or a URL-named claim
	// ("https://example.com/groups"). Default: "groups".
	GroupsClaim string
	// CABundlePEM holds extra PEM certificate authorities to trust for this
	// provider, for a provider behind a private CA. Default: none.
	CABundlePEM string
	// AllowPrivateNetwork allows the provider to live on a private or
	// loopback address. Default: false, which blocks private networks.
	AllowPrivateNetwork bool
	// AllowCrossSiteEndpoints allows discovered endpoints on another site
	// than the issuer's. Default: false.
	AllowCrossSiteEndpoints bool
	// Version changes whenever the configuration changes; the client drops
	// its cached discovery and keys when it sees another value.
	Version int64
}

// Validate checks that the provider has an ID, an absolute issuer URL
// without query or fragment, a client ID, and a parsable CA bundle. It does
// not decide whether the issuer's scheme or address is allowed: the
// client's network policy does that on use. The error wraps
// [ErrInvalidProvider] and never includes the client secret.
func (p Provider) Validate() error {
	switch {
	case p.ID == "":
		return fmt.Errorf("%w: empty id", ErrInvalidProvider)
	case p.ClientID == "":
		return fmt.Errorf("%w: empty client id", ErrInvalidProvider)
	}
	u, err := url.Parse(p.Issuer)
	switch {
	case err != nil || u.Host == "" || u.Opaque != "":
		return fmt.Errorf("%w: issuer is not an absolute url", ErrInvalidProvider)
	case u.RawQuery != "" || u.Fragment != "" || u.User != nil:
		return fmt.Errorf("%w: issuer has a query, fragment or user information", ErrInvalidProvider)
	}
	if _, err := p.roots(); err != nil {
		return err
	}
	return nil
}

func (p Provider) roots() ([]*x509.Certificate, error) {
	if strings.TrimSpace(p.CABundlePEM) == "" {
		return nil, nil
	}
	var certs []*x509.Certificate
	rest := []byte(p.CABundlePEM)
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%w: bad certificate in ca bundle", ErrInvalidProvider)
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, fmt.Errorf("%w: ca bundle has no certificate", ErrInvalidProvider)
	}
	return certs, nil
}

func (p Provider) scopes() []string {
	in := p.Scopes
	if len(in) == 0 {
		in = []string{"email", "profile"}
	}
	out := []string{"openid"}
	seen := map[string]bool{"openid": true}
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (p Provider) groupsClaim() string {
	if p.GroupsClaim == "" {
		return "groups"
	}
	return p.GroupsClaim
}

// fingerprint is what must not change for cached discovery to stay valid.
func (p Provider) fingerprint() string {
	return fmt.Sprintf("%d|%s|%s|%t|%t", p.Version, p.Issuer, p.CABundlePEM, p.AllowPrivateNetwork, p.AllowCrossSiteEndpoints)
}

// String returns the provider's ID, issuer and client ID; never the secret.
func (p Provider) String() string {
	return fmt.Sprintf("oidc.Provider{ID: %q, Issuer: %q, ClientID: %q}", p.ID, p.Issuer, p.ClientID)
}

// GoString implements [fmt.GoStringer] like [Provider.String].
func (p Provider) GoString() string { return p.String() }

// LogValue implements [slog.LogValuer]: ID, issuer and client ID only.
func (p Provider) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("id", p.ID),
		slog.String("issuer", p.Issuer),
		slog.String("client_id", p.ClientID),
	)
}
