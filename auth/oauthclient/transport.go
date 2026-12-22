package oauthclient

import (
	"context"
	"net/http"

	"golang.org/x/oauth2"
)

type tokenSource func() (*oauth2.Token, error)

// Token implements oauth2.TokenSource.
func (f tokenSource) Token() (*oauth2.Token, error) { return f() }

// TokenSource adapts [Manager.Token] to libraries that take an
// oauth2.TokenSource. Every call uses ctx, so it lasts as long as ctx does.
// Do not wrap it in oauth2.ReuseTokenSource (as oauth2.NewClient does) if
// disconnecting and reauthorization must take effect before the token
// expires; prefer [Manager.Client].
func (m *Manager) TokenSource(ctx context.Context, owner string) oauth2.TokenSource {
	return tokenSource(func() (*oauth2.Token, error) { return m.Token(ctx, owner) })
}

// Client returns an HTTP client that calls APIs as owner. It is
// [Manager.Transport] over the transport of [WithHTTPClient].
func (m *Manager) Client(owner string) *http.Client {
	return &http.Client{Transport: m.Transport(owner, m.http.Transport)}
}

// Transport returns a RoundTripper that sets owner's access token on each
// request, taken with the request's context, and sends it through base (nil
// means http.DefaultTransport). A redirect to another scheme or host is
// sent without the token. A 401 response is returned as it is; call
// [Manager.Refresh] and retry if the provider can revoke tokens early.
func (m *Manager) Transport(owner string, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &transport{m: m, owner: owner, base: base}
}

type transport struct {
	m     *Manager
	owner string
	base  http.RoundTripper
}

// RoundTrip implements http.RoundTripper.
func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	first := req
	for first.Response != nil && first.Response.Request != nil {
		first = first.Response.Request
	}
	if first.URL.Scheme != req.URL.Scheme || first.URL.Host != req.URL.Host {
		return t.base.RoundTrip(req) //nolint:wrapcheck // a RoundTripper passes errors through
	}
	tok, err := t.m.Token(req.Context(), t.owner)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	req = req.Clone(req.Context())
	tok.SetAuthHeader(req)
	return t.base.RoundTrip(req) //nolint:wrapcheck // a RoundTripper passes errors through
}
