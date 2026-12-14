package s3

import (
	"context"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"iter"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/redact"
)

// MaxPutSize is the largest object one [Client.Put] may upload: the S3
// single-request limit of 5 GiB.
const MaxPutSize int64 = 5 << 30

// DefaultRegion is the region used when [Config.Region] is empty.
const DefaultRegion = "us-east-1"

// DefaultHeaderTimeout bounds the wait for response headers unless
// [WithHeaderTimeout] says otherwise.
const DefaultHeaderTimeout = 30 * time.Second

// maxErrorBody bounds the error document read from a failed response.
const maxErrorBody = 64 << 10

// maxListBody bounds one listing page.
const maxListBody = 32 << 20

// ErrInvalidOption is wrapped by the errors [New] returns for an invalid
// [Config] or option, and by the methods of [Client] for an invalid
// argument such as an empty key or a negative offset.
var ErrInvalidOption = errors.New("s3: invalid option")

// ErrNotFound matches (through [errors.Is]) the *[Error] for a missing
// object: a 404 whose code is NoSuchKey or empty, as HEAD answers carry no
// body. A missing bucket (NoSuchBucket) is not ErrNotFound.
var ErrNotFound = errors.New("s3: not found")

// ErrRangeNotHonored is returned by [Client.GetRange] when the server
// answers a range request with something other than 206 Partial Content (or
// 200 holding no more than the requested bytes of a range that starts at
// zero), or a 206 whose Content-Range does not start at the requested offset.
var ErrRangeNotHonored = errors.New("s3: range request not honored")

// ErrListLoop is returned by the list iterators when the server returns a
// continuation token it already returned, which would otherwise loop forever.
var ErrListLoop = errors.New("s3: listing did not advance")

// ErrListIncomplete is returned by the list iterators when the server says
// the listing is truncated but gives no continuation token to fetch the rest
// (a ListObjects V1-only or non-conforming server). The entries already
// yielded are not the whole listing.
var ErrListIncomplete = errors.New("s3: truncated listing without continuation token")

// Config describes a bucket and how to reach it. The zero Config is not
// valid: Endpoint, Bucket, AccessKey and SecretKey are required.
type Config struct {
	// Endpoint is the service origin, for example
	// https://s3.eu-central-1.amazonaws.com or
	// https://<account>.r2.cloudflarestorage.com: scheme, host and optional
	// port, with no path, query or user information. Plain http is accepted
	// only when Policy.AllowHTTP allows the host.
	Endpoint string

	// Region is the signing region. Default: [DefaultRegion]. Cloudflare R2
	// uses "auto".
	Region string

	// Bucket is the bucket name: 3 to 63 lowercase letters, digits, dots or
	// hyphens, not shaped like an IP address and without ".." ".-" or "-.".
	// A name with dots needs PathStyle: with virtual-hosted addressing it
	// would not match the provider's wildcard certificate, so [New] refuses
	// it.
	Bucket string

	// AccessKey is the access key ID.
	AccessKey string

	// SecretKey is the secret access key. It never appears in errors or
	// logs.
	SecretKey redact.Secret[string]

	// PathStyle addresses the bucket as <endpoint>/<bucket>/<key> (MinIO,
	// IP-literal and localhost endpoints). When false the bucket is part of
	// the host: <bucket>.<endpoint host>/<key>; an IP-literal endpoint is
	// then refused.
	PathStyle bool

	// CABundlePEM adds PEM certificate authorities to the roots the client
	// trusts. Verification is never disabled.
	CABundlePEM []byte

	// Policy decides which addresses and schemes the client may use. Nil
	// means the zero [netpolicy.Policy]: https only, public addresses only.
	// Set AllowPrivate for an endpoint on a private network, and AllowHTTP
	// for plain http. The client does not modify the Policy.
	Policy *netpolicy.Policy
}

// ClientOption configures [New].
type ClientOption func(*clientOptions)

type clientOptions struct {
	now           func() time.Time
	headerTimeout time.Duration
	httpClient    *http.Client
}

// WithClock sets the clock that stamps request signatures. Default:
// [time.Now].
func WithClock(now func() time.Time) ClientOption {
	return func(o *clientOptions) { o.now = now }
}

// WithHeaderTimeout bounds the wait for response headers. Bodies are not
// bounded: cancel the context to stop a transfer. Default:
// [DefaultHeaderTimeout]. It is ignored when [WithHTTPClient] is used: set
// the timeout on that client's transport instead.
func WithHeaderTimeout(d time.Duration) ClientOption {
	return func(o *clientOptions) { o.headerTimeout = d }
}

// WithHTTPClient replaces the client built from [Config.Policy] and
// [Config.CABundlePEM]. The replacement is yours to secure: nothing enforces
// the address policy on it. It is meant for tests, such as the client of
// package s3test, and for custom transports. Redirects stay refused: the
// client is copied and its CheckRedirect replaced.
func WithHTTPClient(c *http.Client) ClientOption {
	return func(o *clientOptions) { o.httpClient = c }
}

// Client talks to one bucket. A Client is safe for concurrent use; build one
// and reuse it.
type Client struct {
	cfg  Config // cfg.SecretKey stays a redact.Secret: revealed only to sign
	base *url.URL
	http *http.Client
	now  func() time.Time
}

// Object describes a stored object.
type Object struct {
	// Key is the object key.
	Key string
	// Size is the size in bytes.
	Size int64
	// LastModified is the modification time in UTC; zero when the server
	// did not say.
	LastModified time.Time
}

// Error is an error response from the object store. It is returned (possibly
// wrapped) by every [Client] method when the server answers with a status of
// 300 or more.
type Error struct {
	// Status is the HTTP status code.
	Status int
	// Code is the S3 error code, such as NoSuchKey or AccessDenied; empty
	// when the response had no error document (HEAD answers never do).
	Code string
	// Message is the human-readable message from the error document.
	Message string
	// RequestID identifies the request on the server side, for support.
	RequestID string
}

// Error implements error.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("s3: ")
	if e.Code != "" {
		b.WriteString(e.Code)
		if e.Message != "" {
			b.WriteString(": " + e.Message)
		}
		fmt.Fprintf(&b, " (HTTP %d", e.Status)
	} else {
		fmt.Fprintf(&b, "HTTP %d", e.Status)
		b.WriteString(" (")
		b.WriteString(http.StatusText(e.Status))
	}
	if e.RequestID != "" {
		b.WriteString(", request " + e.RequestID)
	}
	b.WriteString(")")
	return b.String()
}

// Is reports whether target is [ErrNotFound] and e is a missing-object
// answer.
func (e *Error) Is(target error) bool {
	return target == ErrNotFound && e.Status == http.StatusNotFound && (e.Code == "" || e.Code == "NoSuchKey")
}

type errorDoc struct {
	Code      string `xml:"Code"`
	Message   string `xml:"Message"`
	RequestID string `xml:"RequestId"`
}

// New validates cfg and returns a client for its bucket. It makes no
// request.
//
// Errors wrap [ErrInvalidOption] for a bad endpoint, bucket, credentials or
// CA bundle, and [netpolicy.ErrScheme] or [netpolicy.ErrBlockedAddress] when
// the policy refuses the endpoint (plain http, or an IP literal outside the
// allowed ranges). A host name that resolves to a refused address is refused
// when the connection is made: the request then fails with an error
// wrapping [netpolicy.ErrBlockedAddress].
func New(cfg Config, opts ...ClientOption) (*Client, error) {
	o := clientOptions{now: time.Now, headerTimeout: DefaultHeaderTimeout}
	for _, opt := range opts {
		opt(&o)
	}
	if o.now == nil {
		return nil, fmt.Errorf("%w: nil clock", ErrInvalidOption)
	}
	u, err := url.Parse(strings.TrimRight(cfg.Endpoint, "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return nil, fmt.Errorf("%w: endpoint must be an origin such as https://s3.example.com", ErrInvalidOption)
	}
	if !validBucket(cfg.Bucket) {
		return nil, fmt.Errorf("%w: bucket must be 3-63 lowercase letters, digits, dots or hyphens, not IP-shaped", ErrInvalidOption)
	}
	if !cfg.PathStyle {
		if strings.Contains(cfg.Bucket, ".") {
			return nil, fmt.Errorf("%w: bucket with dots needs PathStyle (virtual-hosted TLS names cannot match)", ErrInvalidOption)
		}
		if _, err := netip.ParseAddr(u.Hostname()); err == nil {
			return nil, fmt.Errorf("%w: virtual-hosted addressing needs a host name endpoint, not an IP address: set PathStyle", ErrInvalidOption)
		}
	}
	if cfg.AccessKey == "" || cfg.SecretKey.Reveal() == "" {
		return nil, fmt.Errorf("%w: access key and secret key are required", ErrInvalidOption)
	}
	if cfg.Region == "" {
		cfg.Region = DefaultRegion
	}
	var policy netpolicy.Policy
	if cfg.Policy != nil {
		policy = *cfg.Policy
	}
	if err := policy.CheckURL(u); err != nil {
		return nil, fmt.Errorf("s3: endpoint: %w", err)
	}
	hc := o.httpClient
	if hc != nil {
		cp := *hc
		hc = &cp
		hc.CheckRedirect = noRedirects
	} else {
		certs, err := parsePEM(cfg.CABundlePEM)
		if err != nil {
			return nil, err
		}
		policy.ExtraRoots = append(append([]*x509.Certificate(nil), policy.ExtraRoots...), certs...)
		hc = policy.StreamingClient(o.headerTimeout)
	}
	return &Client{cfg: cfg, base: u, http: hc, now: o.now}, nil
}

func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func parsePEM(bundle []byte) ([]*x509.Certificate, error) {
	if len(bundle) == 0 {
		return nil, nil
	}
	var certs []*x509.Certificate
	for rest := bundle; ; {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%w: CA bundle: %w", ErrInvalidOption, err)
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, fmt.Errorf("%w: CA bundle holds no certificates", ErrInvalidOption)
	}
	return certs, nil
}

func validBucket(b string) bool {
	if len(b) < 3 || len(b) > 63 {
		return false
	}
	if strings.Contains(b, "..") || strings.Contains(b, ".-") || strings.Contains(b, "-.") {
		return false
	}
	if _, err := netip.ParseAddr(b); err == nil {
		return false
	}
	for i := range len(b) {
		c := b[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '-' {
			return false
		}
	}
	return b[0] != '.' && b[0] != '-' && b[len(b)-1] != '.' && b[len(b)-1] != '-'
}

// requestURL returns the URL for key (empty for the bucket itself) with the
// bucket placed in the path or the host.
func (c *Client) requestURL(key string, q url.Values) *url.URL {
	u := *c.base
	p := "/" + key
	if c.cfg.PathStyle {
		p = "/" + c.cfg.Bucket + p
	} else {
		u.Host = c.cfg.Bucket + "." + c.base.Host
	}
	u.Path = p
	u.RawPath = uriEncode(p, true)
	u.RawQuery = canonicalQuery(q)
	return &u
}

// do sends one signed request. A response with status 300 or more is turned
// into an *Error and its body closed; otherwise the caller closes the body.
func (c *Client) do(ctx context.Context, method, key string, q url.Values, hdr http.Header, body io.Reader, size int64, payloadHash string) (*http.Response, error) {
	u := c.requestURL(key, q)
	if body != nil && size == 0 {
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("s3: build request: %w", err)
	}
	if body != nil {
		req.ContentLength = size
	}
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	sign(req, payloadHash, c.cfg.AccessKey, c.cfg.SecretKey.Reveal(), c.cfg.Region, c.now())
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("s3: %s %s: %w", method, key, scrub(err))
	}
	if resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		return nil, readError(resp)
	}
	return resp, nil
}

// scrub drops the URL that net/http puts in its errors, which would repeat
// the key and query already named by the caller.
func scrub(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return ue.Err
	}
	return err
}

func readError(resp *http.Response) *Error {
	e := &Error{Status: resp.StatusCode, RequestID: resp.Header.Get("X-Amz-Request-Id")}
	if b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody)); len(b) > 0 {
		var d errorDoc
		if xml.Unmarshal(b, &d) == nil {
			e.Code, e.Message = d.Code, d.Message
			if d.RequestID != "" {
				e.RequestID = d.RequestID
			}
		}
	}
	return e
}

// finish drains and closes the body of a response whose content is not
// needed.
func finish(resp *http.Response) error {
	_, _ = io.Copy(io.Discard, resp.Body)
	if err := resp.Body.Close(); err != nil {
		return fmt.Errorf("s3: close response: %w", err)
	}
	return nil
}

// maxKeyLen is the S3 limit on the UTF-8 length of an object key.
const maxKeyLen = 1024

// checkKey refuses keys that proxies may rewrite or S3 rejects: empty, longer
// than 1024 bytes, invalid UTF-8, or holding a "." or ".." path segment. A
// leading "/" is allowed and sent as an empty first segment.
func checkKey(key string) error {
	switch {
	case key == "":
		return fmt.Errorf("%w: empty key", ErrInvalidOption)
	case len(key) > maxKeyLen:
		return fmt.Errorf("%w: key is %d bytes, limit %d", ErrInvalidOption, len(key), maxKeyLen)
	case !utf8.ValidString(key):
		return fmt.Errorf("%w: key is not valid UTF-8", ErrInvalidOption)
	}
	for seg := range strings.SplitSeq(key, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("%w: key has a %q path segment", ErrInvalidOption, seg)
		}
	}
	return nil
}

// Put uploads size bytes from r as key, replacing any existing object.
//
// sha256 is the raw 32-byte SHA-256 of the content, which the server
// verifies; nil sends the body without a content hash (UNSIGNED-PAYLOAD,
// acceptable over TLS). r is read as it is sent, not buffered: it must
// deliver exactly size bytes. A Put is not retried, so r needs no rewinding.
//
// Errors wrap [ErrInvalidOption] for an empty key, a negative size, a size
// above [MaxPutSize] or a hash that is not 32 bytes; a failure to reach the
// server is returned wrapped; a server refusal is an *[Error].
func (c *Client) Put(ctx context.Context, key string, r io.Reader, size int64, sha256 []byte) error {
	if err := checkKey(key); err != nil {
		return err
	}
	if size < 0 || size > MaxPutSize {
		return fmt.Errorf("%w: object size %d outside 0..%d", ErrInvalidOption, size, MaxPutSize)
	}
	payload := unsignedPayload
	if sha256 != nil {
		if len(sha256) != 32 {
			return fmt.Errorf("%w: sha256 is %d bytes, want 32", ErrInvalidOption, len(sha256))
		}
		payload = hex.EncodeToString(sha256)
	}
	if r == nil {
		r = http.NoBody
	}
	resp, err := c.do(ctx, http.MethodPut, key, nil, nil, r, size, payload)
	if err != nil {
		return err
	}
	return finish(resp)
}

// Get opens the object for streaming and returns its body and size. The
// size is -1 when the server did not say (a chunked response). The caller
// must close the body.
//
// A missing object returns an *[Error] that matches [ErrNotFound].
func (c *Client) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if err := checkKey(key); err != nil {
		return nil, 0, err
	}
	resp, err := c.do(ctx, http.MethodGet, key, nil, nil, nil, 0, emptySHA256)
	if err != nil {
		return nil, 0, err
	}
	return resp.Body, resp.ContentLength, nil
}

// GetRange opens n bytes of the object starting at off; a negative n reads
// to the end of the object. It returns the body and the number of bytes it
// holds (shorter than n when the object ends first). The caller must close
// the body. n == 0 returns an empty body without a request.
//
// The size is -1 when the server did not say (a chunked 206).
//
// Errors wrap [ErrInvalidOption] for an invalid key or a negative offset;
// [ErrRangeNotHonored] when the server ignores the range; an *[Error] with
// status 416 when off is at or beyond the end of the object, and one that
// matches [ErrNotFound] for a missing object.
func (c *Client) GetRange(ctx context.Context, key string, off, n int64) (io.ReadCloser, int64, error) {
	if err := checkKey(key); err != nil {
		return nil, 0, err
	}
	if off < 0 {
		return nil, 0, fmt.Errorf("%w: negative range offset %d", ErrInvalidOption, off)
	}
	if n == 0 {
		return http.NoBody, 0, nil
	}
	spec := "bytes=" + strconv.FormatInt(off, 10) + "-"
	if n > math.MaxInt64-off {
		n = -1 // the end would overflow: read to the end of the object
	}
	if n > 0 {
		spec += strconv.FormatInt(off+n-1, 10)
	}
	resp, err := c.do(ctx, http.MethodGet, key, nil, http.Header{"Range": {spec}}, nil, 0, emptySHA256)
	if err != nil {
		return nil, 0, err
	}
	// A range that covers the whole object may be answered with a 200, as
	// long as it holds no more than was asked for.
	ok := false
	switch resp.StatusCode {
	case http.StatusPartialContent:
		ok = rangeStarts(resp.Header.Get("Content-Range"), off)
	case http.StatusOK:
		ok = off == 0 && (n < 0 || (resp.ContentLength >= 0 && resp.ContentLength <= n))
	}
	if !ok {
		_ = resp.Body.Close()
		return nil, 0, fmt.Errorf("%w: %s answered HTTP %d", ErrRangeNotHonored, key, resp.StatusCode)
	}
	return resp.Body, resp.ContentLength, nil
}

// rangeStarts reports whether a Content-Range header ("bytes 5-9/20") starts
// at off. An absent or unparseable header is accepted: only a clearly wrong
// start is refused.
func rangeStarts(h string, off int64) bool {
	rest, ok := strings.CutPrefix(h, "bytes ")
	if !ok {
		return true
	}
	start, _, _ := strings.Cut(rest, "-")
	v, err := strconv.ParseInt(start, 10, 64)
	return err != nil || v == off
}

// Stat returns the object's size and modification time without fetching
// its content (HEAD). A missing object returns an *[Error] that matches
// [ErrNotFound].
func (c *Client) Stat(ctx context.Context, key string) (Object, error) {
	if err := checkKey(key); err != nil {
		return Object{}, err
	}
	resp, err := c.do(ctx, http.MethodHead, key, nil, nil, nil, 0, emptySHA256)
	if err != nil {
		return Object{}, err
	}
	_ = resp.Body.Close()
	o := Object{Key: key, Size: resp.ContentLength}
	if t, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		o.LastModified = t.UTC()
	}
	return o, nil
}

// Delete removes the object. Deleting a missing object succeeds, as in S3.
func (c *Client) Delete(ctx context.Context, key string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodDelete, key, nil, nil, nil, 0, emptySHA256)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return finish(resp)
}

type listResult struct {
	Contents []struct {
		Key          string    `xml:"Key"`
		Size         int64     `xml:"Size"`
		LastModified time.Time `xml:"LastModified"`
	} `xml:"Contents"`
	CommonPrefixes []struct {
		Prefix string `xml:"Prefix"`
	} `xml:"CommonPrefixes"`
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
}

// pages walks ListObjectsV2 pages for prefix, with an optional delimiter.
func (c *Client) pages(ctx context.Context, prefix, delimiter string) iter.Seq2[*listResult, error] {
	return func(yield func(*listResult, error) bool) {
		token := ""
		seen := map[string]bool{}
		for {
			q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
			if delimiter != "" {
				q.Set("delimiter", delimiter)
			}
			if token != "" {
				q.Set("continuation-token", token)
			}
			res, err := c.listPage(ctx, q)
			if err != nil {
				yield(nil, err)
				return
			}
			if !yield(res, nil) {
				return
			}
			if !res.IsTruncated {
				return
			}
			if res.NextContinuationToken == "" {
				yield(nil, ErrListIncomplete)
				return
			}
			if seen[res.NextContinuationToken] {
				yield(nil, ErrListLoop)
				return
			}
			seen[res.NextContinuationToken] = true
			token = res.NextContinuationToken
		}
	}
}

func (c *Client) listPage(ctx context.Context, q url.Values) (*listResult, error) {
	resp, err := c.do(ctx, http.MethodGet, "", q, nil, nil, 0, emptySHA256)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxListBody))
	if err != nil {
		return nil, fmt.Errorf("s3: read listing: %w", scrub(err))
	}
	var lr listResult
	if err := xml.Unmarshal(b, &lr); err != nil {
		return nil, fmt.Errorf("s3: decode listing: %w", err)
	}
	return &lr, nil
}

// List iterates over every object whose key starts with prefix, in key
// order, fetching one page (ListObjectsV2) at a time as the loop advances. A
// failure is yielded as the final element with a zero Object; stopping the
// loop early stops the requests. The iterator is single-use per range loop
// but may be created again from the same Client.
//
// Errors are an *[Error] from the server, [ErrListLoop], [ErrListIncomplete]
// and the transport errors of the requests. A nonexistent prefix yields nothing.
func (c *Client) List(ctx context.Context, prefix string) iter.Seq2[Object, error] {
	return func(yield func(Object, error) bool) {
		for res, err := range c.pages(ctx, prefix, "") {
			if err != nil {
				yield(Object{}, err)
				return
			}
			for _, o := range res.Contents {
				if !yield(Object{Key: o.Key, Size: o.Size, LastModified: o.LastModified.UTC()}, nil) {
					return
				}
			}
		}
	}
}

// ListPrefixes iterates over the common prefixes one level below prefix
// ("folders", using "/" as the delimiter): one entry per prefix, however
// many objects it holds. Each entry is the full prefix and ends with "/".
// Pagination and errors are as for [Client.List].
func (c *Client) ListPrefixes(ctx context.Context, prefix string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		for res, err := range c.pages(ctx, prefix, "/") {
			if err != nil {
				yield("", err)
				return
			}
			for _, p := range res.CommonPrefixes {
				if !yield(p.Prefix, nil) {
					return
				}
			}
		}
	}
}
