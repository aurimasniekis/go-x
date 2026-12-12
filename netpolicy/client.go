package netpolicy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"syscall"
	"time"
)

const (
	// DefaultTimeout is the request timeout [Policy.Client] uses when given
	// zero or a negative duration, and the one [Policy.Fetch] uses when it
	// builds its own client.
	DefaultTimeout = 30 * time.Second

	// DefaultMaxBytes is the response body limit [Policy.Fetch] uses when
	// given zero or a negative limit: 1 MiB.
	DefaultMaxBytes int64 = 1 << 20

	// maxHeaderBytes bounds response headers.
	maxHeaderBytes = 64 << 10
)

// Client returns an HTTP client that enforces p on every connection:
//
//   - Each address is checked with [Policy.CheckAddr] after the host name
//     is resolved and immediately before the socket connects, so DNS
//     rebinding (a name that resolves to a public address when checked and
//     a private one when used) cannot get around the policy. A refused
//     connection fails with an error wrapping [ErrBlockedAddress].
//   - No proxy is used, whatever HTTP_PROXY and HTTPS_PROXY say.
//   - Redirects are not followed: a 3xx response is returned to the caller
//     as it is.
//   - TLS 1.2 is the minimum; certificates are verified against the system
//     roots plus [Policy.ExtraRoots].
//   - Response headers are limited to 64 KiB, and the whole request,
//     body included, to timeout. Zero or a negative timeout means
//     [DefaultTimeout].
//
// The client does not check URLs: call [Policy.CheckURL] first, or use
// [Policy.Fetch], which does both. Each call builds a new transport with
// its own connection pool, so create one client per policy and reuse it.
// The client is safe for concurrent use.
func (p Policy) Client(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &http.Client{
		Transport:     p.transport(nil, timeout),
		CheckRedirect: noRedirects,
		Timeout:       timeout,
	}
}

func noRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// transport builds the policy-enforcing transport. r overrides the
// resolver (tests inject a fake one); nil uses the default.
func (p Policy) transport(r *net.Resolver, timeout time.Duration) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   min(timeout, DefaultTimeout),
		KeepAlive: DefaultTimeout,
		Resolver:  r,
		Control:   p.control,
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if len(p.ExtraRoots) > 0 {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		for _, c := range p.ExtraRoots {
			pool.AddCert(c)
		}
		tlsConfig.RootCAs = pool
	}
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            dialer.DialContext,
		TLSClientConfig:        tlsConfig,
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    min(timeout, 10*time.Second),
		ResponseHeaderTimeout:  timeout,
		MaxResponseHeaderBytes: maxHeaderBytes,
		MaxIdleConns:           16,
		IdleConnTimeout:        90 * time.Second,
		ExpectContinueTimeout:  time.Second,
	}
}

// control runs on every connection attempt after name resolution, with the
// literal address about to be connected to.
func (p Policy) control(network, address string, _ syscall.RawConn) error {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return fmt.Errorf("%w: network %q", ErrBlockedAddress, network)
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: unparsable address", ErrBlockedAddress)
	}
	return p.CheckAddr(ap.Addr())
}

// Fetched is a successful response read by [Policy.Fetch].
type Fetched struct {
	// StatusCode is the response's 2xx status code.
	StatusCode int
	// Header holds the response headers.
	Header http.Header
	// Body is the whole response body, at most the limit given to Fetch.
	Body []byte
}

// StatusError reports a response whose status is not 2xx, including
// redirects, which [Policy.Fetch] never follows. Use [errors.As] to read
// the code.
type StatusError struct {
	// StatusCode is the response's status code.
	StatusCode int
}

// Error returns "unexpected status " and the code with its text.
func (e *StatusError) Error() string {
	return "unexpected status " + strconv.Itoa(e.StatusCode) + " " + http.StatusText(e.StatusCode)
}

// Fetch sends a GET request for rawURL under p and reads the whole response
// body, up to maxBytes (zero or negative means [DefaultMaxBytes]).
//
// WARNING: c must be built by [Policy.Client]. Any other client (including
// [http.DefaultClient]) has no dial-time address check and may use a
// proxy, so a host name that resolves to an internal address gets through;
// only the URL is checked up front. Pass nil to let Fetch build a correct
// client.
//
// It parses rawURL and checks it with [Policy.CheckURL], then sends the
// request with c, which should come from [Policy.Client]: only that
// client checks the addresses that host names resolve to. A nil c uses a
// fresh p.Client([DefaultTimeout]). Fetch never follows redirects, even
// when c would.
//
// Errors wrap [ErrInvalidURL], [ErrScheme] or [ErrBlockedAddress] when the
// policy refuses the request, [ErrTooLarge] when the body exceeds
// maxBytes, a [*StatusError] for a status other than 2xx, and the
// transport's error (including ctx's) otherwise. They name the URL's
// scheme and host but never its path, query or user information, which
// may carry secrets.
func (p Policy) Fetch(ctx context.Context, c *http.Client, rawURL string, maxBytes int64) (*Fetched, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return nil, fmt.Errorf("%w: %w", ErrInvalidURL, err)
	}
	if err := p.CheckURL(u); err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if maxBytes == math.MaxInt64 {
		// Keep maxBytes+1 below from overflowing.
		maxBytes--
	}
	if c == nil {
		c = p.Client(DefaultTimeout)
		defer c.CloseIdleConnections()
	}
	client := *c
	client.CheckRedirect = noRedirects

	origin := u.Scheme + "://" + u.Host
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("netpolicy: fetch %s: %w", origin, ErrInvalidURL)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return nil, fmt.Errorf("netpolicy: fetch %s: %w", origin, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("netpolicy: fetch %s: %w", origin, &StatusError{StatusCode: resp.StatusCode})
	}
	if resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("netpolicy: fetch %s: %w: %d bytes declared, limit %d", origin, ErrTooLarge, resp.ContentLength, maxBytes)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("netpolicy: fetch %s: read body: %w", origin, err)
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("netpolicy: fetch %s: %w: limit %d bytes", origin, ErrTooLarge, maxBytes)
	}
	return &Fetched{StatusCode: resp.StatusCode, Header: resp.Header, Body: body}, nil
}
