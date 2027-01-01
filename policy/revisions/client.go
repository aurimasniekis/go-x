package revisions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// ClientOption configures [NewClient].
type ClientOption func(*Client) error

// WithWait makes a [Client.Loader] ask the server to hold an answer that has
// nothing new for up to d (long polling). The default is 0: the server answers
// at once. The server holds no longer than its own [WithMaxWait]. The
// timeouts of the http.Client, of the Loader's context and of proxies on the
// way must all be longer than d. A negative d is invalid.
func WithWait(d time.Duration) ClientOption {
	return func(c *Client) error {
		if d < 0 {
			return fmt.Errorf("%w: wait is negative", ErrInvalidOption)
		}
		c.wait = d
		return nil
	}
}

// WithMaxDocumentSize sets the largest document, in bytes, that a
// [Client.Loader] takes; the default is [DefaultMaxContentSize]. Raise it
// together with the server's [WithMaxContentSize]. It must be positive and at
// most 1 GiB.
func WithMaxDocumentSize(size int) ClientOption {
	return func(c *Client) error {
		if size <= 0 || size > 1<<30 {
			return fmt.Errorf("%w: max document size must be positive and at most 1 GiB", ErrInvalidOption)
		}
		c.maxSize = size
		return nil
	}
}

// Client follows the documents of a [Handler] in another process. Make one
// with [NewClient]; the zero value is not usable. It is safe for concurrent
// use.
type Client struct {
	base    url.URL
	hc      http.Client
	wait    time.Duration
	maxSize int
}

// NewClient returns a Client of the [Handler] at baseURL, an absolute http or
// https URL without user information, query or fragment. Credentials and TLS
// settings belong to hc, nil meaning [http.DefaultClient]; the package adds
// none, so use https wherever the network is not trusted. The client follows
// no redirects. An invalid argument or option is an error wrapping
// [ErrInvalidOption].
func NewClient(baseURL string, hc *http.Client, opts ...ClientOption) (*Client, error) {
	u, err := url.Parse(baseURL)
	// The URL is not echoed: it can hold a password.
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("revisions: %w: base URL", ErrInvalidOption)
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	c := &Client{base: *u, hc: *hc, maxSize: DefaultMaxContentSize}
	c.hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o(c); err != nil {
			return nil, fmt.Errorf("revisions: %w", err)
		}
	}
	return c, nil
}

// Loader returns [Store.Load] of name over HTTP, with the same arguments and
// answers: have is the [Head] of the revision the caller holds, the zero Head
// when it has none. The Revision it returns has no Author and Note, and its
// Content matches its digest.
//
// Unlike Store.Load it does not hand over a document that is older than have:
// when the server holds a lower sequence, the same one with another digest, or
// no active revision although have has one, the error wraps [ErrRegressed]. A
// caller with the zero Head has nothing to compare with and takes what it
// gets.
//
// Only a success or [ErrUnchanged] confirms the document. Other errors wrap
// [ErrNotActive], [ErrForbidden], [ErrCorrupt] (the content does not match the
// digest), [ErrTooLarge], [ErrResponse] (the server did not answer as a
// Handler does), [ErrInvalidOption] (the name) or the error of the request.
func (c *Client) Loader(name string) func(ctx context.Context, have Head) (Revision, Head, error) {
	return func(ctx context.Context, have Head) (Revision, Head, error) {
		r, h, err := c.load(ctx, name, have)
		if err != nil {
			return Revision{}, Head{}, fmt.Errorf("revisions: load %q: %w", name, err)
		}
		return r, h, nil
	}
}

func (c *Client) load(ctx context.Context, name string, have Head) (Revision, Head, error) {
	none := func(err error) (Revision, Head, error) { return Revision{}, Head{}, err }
	if !nameRE.MatchString(name) {
		return none(fmt.Errorf("%w: invalid name", ErrInvalidOption))
	}
	q := url.Values{"name": {name}}
	if have.Sequence > 0 {
		q.Set("sequence", strconv.FormatUint(have.Sequence, 10))
		// Anything else would be refused, and cannot be the active digest.
		if digestRE.MatchString(have.Digest) {
			q.Set("digest", have.Digest)
		}
	}
	if c.wait > 0 {
		q.Set("wait", c.wait.String())
	}
	res, err := c.do(ctx, http.MethodGet, q, nil)
	if err != nil {
		return none(err)
	}
	defer func() {
		// Read on, so that the connection can be used again.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		_ = res.Body.Close()
	}()

	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNoContent:
		if have.Sequence == 0 || res.Header.Get(headerUnchanged) != unchangedValue(have.Sequence, have.Digest) {
			return none(fmt.Errorf("%w: status 204 that does not confirm what is held", ErrResponse))
		}
		return none(ErrUnchanged)
	default:
		err := statusError(res)
		if have.Sequence > 0 && errors.Is(err, ErrNotActive) {
			return none(fmt.Errorf("%w: %w", ErrRegressed, err))
		}
		return none(err)
	}

	body, err := c.readSnapshot(res.Body)
	if err != nil {
		return none(err)
	}
	switch {
	// A store has no sequence above MaxInt64. Taking one would refuse the
	// honest server from then on.
	case body.Name != name || body.Number < 1 || body.Sequence < 1 || body.Sequence > math.MaxInt64:
		return none(fmt.Errorf("%w: not a revision of the name", ErrResponse))
	case len(body.Content) > c.maxSize:
		return none(ErrTooLarge)
	case digest(body.Content) != body.Digest:
		return none(ErrCorrupt)
	case body.Sequence < have.Sequence:
		return none(fmt.Errorf("%w: sequence %d, holding %d", ErrRegressed, body.Sequence, have.Sequence))
	case body.Sequence == have.Sequence && body.Digest != have.Digest:
		return none(fmt.Errorf("%w: sequence %d with another digest", ErrRegressed, body.Sequence))
	case body.Sequence == have.Sequence:
		return none(ErrUnchanged)
	}
	// An empty document decodes as nil.
	content := append([]byte{}, body.Content...)
	return Revision{
		Name: name, Number: body.Number, Digest: body.Digest, Content: content,
		CreatedAt: sqlitedb.FromMillis(body.CreatedAt),
	}, Head{
		Name: name, Number: body.Number, Digest: body.Digest, Sequence: body.Sequence,
		ActivatedAt: sqlitedb.FromMillis(body.ActivatedAt),
	}, nil
}

// readSnapshot reads no more than a document of the largest size can take.
func (c *Client) readSnapshot(r io.Reader) (snapshotBody, error) {
	// Base64 of the content, and room for the other fields.
	limit := int64(c.maxSize+2)/3*4 + 4096
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return snapshotBody{}, fmt.Errorf("read response: %w", err)
	}
	if int64(len(data)) > limit {
		return snapshotBody{}, ErrTooLarge
	}
	var body snapshotBody
	if err := json.Unmarshal(data, &body); err != nil {
		return snapshotBody{}, fmt.Errorf("%w: %w", ErrResponse, err)
	}
	return body, nil
}

// Report sends f to the server, which stores it under the ID that its
// authorize returns for this client: leave f.ID empty, or set it to that ID.
// f.ConfirmedAt is not sent. An Error longer than [MaxFollowerErrorSize] is
// cut, so that a long one does not lose the report.
//
// The error wraps [ErrForbidden] (also for another follower's ID),
// [ErrInvalidOption] (the server refused a field), [ErrFollowerLimit],
// [ErrResponse] or the error of the request.
func (c *Client) Report(ctx context.Context, f Follower) error {
	if err := c.report(ctx, f); err != nil {
		return fmt.Errorf("revisions: report for %q: %w", f.Name, err)
	}
	return nil
}

func (c *Client) report(ctx context.Context, f Follower) error {
	if !nameRE.MatchString(f.Name) {
		return fmt.Errorf("%w: invalid name", ErrInvalidOption)
	}
	maxAge := f.MaxAge.Milliseconds()
	if f.MaxAge%time.Millisecond > 0 {
		maxAge++
	}
	data, err := json.Marshal(reportBody{
		ID: f.ID, Sequence: f.Sequence, Digest: f.Digest, Pending: f.Pending,
		MaxAgeMS: maxAge, Error: cut(f.Error, MaxFollowerErrorSize),
	})
	if err != nil {
		return fmt.Errorf("encode report: %w", err)
	}
	res, err := c.do(ctx, http.MethodPost, url.Values{"name": {f.Name}}, data)
	if err != nil {
		return err
	}
	defer func() {
		// Read on, so that the connection can be used again.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		_ = res.Body.Close()
	}()
	if res.StatusCode != http.StatusNoContent {
		return statusError(res)
	}
	if res.Header.Get(headerReported) == "" {
		return fmt.Errorf("%w: status 204 that does not confirm the report", ErrResponse)
	}
	return nil
}

func (c *Client) do(ctx context.Context, method string, q url.Values, body []byte) (*http.Response, error) {
	u := c.base
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	req.Header.Set("Cache-Control", "no-cache")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	return res, nil
}

// statusError is the error of an answer that is not a success.
func statusError(res *http.Response) error {
	var body errorBody
	// An answer that is not from a Handler may hold anything, or nothing.
	_ = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&body)
	var kind error
	switch {
	case res.StatusCode == http.StatusNotFound && body.Error == codeNotActive:
		return ErrNotActive
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		kind = ErrForbidden
	case res.StatusCode == http.StatusBadRequest:
		kind = ErrInvalidOption
	case res.StatusCode == http.StatusTooManyRequests && body.Error == "follower_limit":
		kind = ErrFollowerLimit
	default:
		kind = ErrResponse
	}
	return fmt.Errorf("%w: status %d", kind, res.StatusCode)
}

// cut makes s valid UTF-8 of at most limit bytes.
func cut(s string, limit int) string {
	s = strings.ToValidUTF8(s, "?")
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}
