package mcpclient

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// Defaults of [HTTPTransport].
const (
	// DefaultMaxBody is the default limit on one upstream HTTP response
	// body: 2 MiB.
	DefaultMaxBody int64 = 2 << 20

	// DefaultHeaderTimeout is the default wait for upstream response
	// headers.
	DefaultHeaderTimeout = 30 * time.Second
)

// HTTPOption configures [HTTPTransport].
type HTTPOption func(*httpConfig)

type httpConfig struct {
	maxBody       int64
	headerTimeout time.Duration
}

// WithMaxBody limits each upstream HTTP response body to n bytes; a longer
// one fails with [ErrTooLarge]. Keep it above the pool's result limit
// ([WithMaxResult]). Default: [DefaultMaxBody]. n must be positive.
func WithMaxBody(n int64) HTTPOption { return func(c *httpConfig) { c.maxBody = n } }

// WithHeaderTimeout bounds the wait for upstream response headers. Default:
// [DefaultHeaderTimeout]. d must be positive.
func WithHeaderTimeout(d time.Duration) HTTPOption {
	return func(c *httpConfig) { c.headerTimeout = d }
}

// HTTPTransport returns a client transport for the MCP streamable HTTP
// endpoint at rawURL, to return from a [Dial] function. Requests go through
// p's guarded client ([netpolicy.Policy.StreamingClient]): every address is
// checked after DNS resolution, no proxy is used, redirects are refused and
// TLS 1.2 is the minimum. headers are set on every request (for
// authorization), replacing any header of the same name; each response body
// is limited ([WithMaxBody]). The standalone server-to-client stream and the
// SDK's own retries are off, so the transport only answers the client's own
// requests.
//
// A nil p means the zero [netpolicy.Policy]: https to public addresses only.
// For an operator-configured local endpoint use [netpolicy.TrustedEndpoint].
// rawURL is checked with [netpolicy.Policy.CheckURL] now; the error wraps
// [ErrDenied] and the netpolicy error it came from, and does not contain the
// URL's path or query. A non-positive option value fails with
// [ErrInvalidOption]. The result is safe to use for one session.
func HTTPTransport(rawURL string, headers map[string]string, p *netpolicy.Policy, opts ...HTTPOption) (mcp.Transport, error) {
	cfg := httpConfig{maxBody: DefaultMaxBody, headerTimeout: DefaultHeaderTimeout}
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.maxBody <= 0 || cfg.headerTimeout <= 0 {
		return nil, fmt.Errorf("%w: limits must be positive", ErrInvalidOption)
	}
	var pol netpolicy.Policy
	if p != nil {
		pol = *p
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDenied, netpolicy.ErrInvalidURL)
	}
	if err := pol.CheckURL(u); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDenied, err)
	}
	c := pol.StreamingClient(cfg.headerTimeout)
	lt := &limitTransport{base: c.Transport, headers: cloneHeaders(headers), maxBody: cfg.maxBody}
	c.Transport = lt
	return &httpTransport{lt: lt, StreamableClientTransport: &mcp.StreamableClientTransport{
		Endpoint:             rawURL,
		HTTPClient:           c,
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
		MaxEventSize:         int(min(cfg.maxBody, 1<<30)),
	}}, nil
}

// httpTransport is the transport [HTTPTransport] returns. The SDK reports a
// body that hit the limit only as a failed request, so the transport
// remembers it for the pool (see [Pool]).
type httpTransport struct {
	*mcp.StreamableClientTransport
	lt *limitTransport
}

// takeLimitHit reports whether a response body exceeded the limit since the
// last call, and clears the flag.
func (t *httpTransport) takeLimitHit() bool { return t.lt.hit.Swap(false) }

func cloneHeaders(h map[string]string) map[string]string {
	out := make(map[string]string, len(h))
	maps.Copy(out, h)
	return out
}

// limitTransport adds the configured headers to every request and bounds
// every response body.
type limitTransport struct {
	base    http.RoundTripper
	headers map[string]string
	maxBody int64
	hit     atomic.Bool
}

// RoundTrip implements [http.RoundTripper].
func (t *limitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range t.headers {
		r.Header.Set(k, v)
	}
	res, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err //nolint:wrapcheck // the HTTP client wraps it in a *url.Error; netpolicy errors must stay matchable
	}
	res.Body = &limitedBody{rc: res.Body, left: t.maxBody, hit: &t.hit}
	return res, nil
}

// limitedBody fails with ErrTooLarge once more than left bytes were read.
type limitedBody struct {
	rc   io.ReadCloser
	left int64
	hit  *atomic.Bool
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		// Only an error if the body really has more.
		var one [1]byte
		n, err := b.rc.Read(one[:])
		if n > 0 {
			b.hit.Store(true)
			return 0, ErrTooLarge
		}
		if err == nil {
			return 0, nil
		}
		return 0, err //nolint:wrapcheck // io.Reader errors such as io.EOF must pass through unchanged
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.rc.Read(p)
	b.left -= int64(n)
	return n, err //nolint:wrapcheck // io.Reader errors such as io.EOF must pass through unchanged
}

// Close implements [io.Closer].
func (b *limitedBody) Close() error {
	return b.rc.Close() //nolint:wrapcheck // pass the body's own close error through
}
