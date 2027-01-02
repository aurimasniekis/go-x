// Package kube is the small Kubernetes API client of the module: JSON over
// HTTP, bounded responses, paginated lists and watches that start again.
package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// LabelInstance is the label that names one workload generation.
const LabelInstance = "go-x-workload/instance"

// Bounds of what is read from the API server.
const (
	maxResponse = 8 << 20
	maxEvent    = 4 << 20
	maxText     = 300
	pageSize    = 200
	maxPages    = 500
)

var (
	// ErrTooLarge reports a response of the API server over the bound.
	ErrTooLarge = errors.New("kubernetes: response of the API server is too large")
	// ErrInvalidURL reports an API server address that cannot be used.
	ErrInvalidURL = errors.New("kubernetes: invalid API server URL")

	errExpired   = errors.New("kubernetes: resource version is too old")
	errRedirect  = errors.New("kubernetes: the API server redirected")
	errMalformed = errors.New("kubernetes: malformed response of the API server")
)

// APIError is an error answer of the API server.
type APIError struct {
	Op      string // the request, such as "GET /api/v1/namespaces/a"
	Status  int    // the HTTP status
	Reason  string // such as "AlreadyExists" or "Conflict"
	Message string // untrusted text of the server, shortened, on one line
}

// Error describes the request, the status and the message of the server.
func (e *APIError) Error() string {
	return fmt.Sprintf("kubernetes: %s: API server answered %d %s: %s", e.Op, e.Status, e.Reason, e.Message)
}

func status(err error, code int) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == code
}

// IsNotFound reports an answer that the object or the resource does not exist.
func IsNotFound(err error) bool { return status(err, http.StatusNotFound) }

// IsConflict reports a precondition that did not hold.
func IsConflict(err error) bool { return status(err, http.StatusConflict) }

// IsExists reports a create of an object that exists. The server answers both
// this and a lost update with 409, and only the reason tells them apart.
func IsExists(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusConflict && e.Reason == "AlreadyExists"
}

// IsForbidden reports a request that the account may not make.
func IsForbidden(err error) bool {
	return status(err, http.StatusForbidden) || status(err, http.StatusUnauthorized)
}

// Clean shortens untrusted text and removes what could forge a log line.
func Clean(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxText {
		s = s[:maxText] + "..."
	}
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}

// Client talks to one API server.
type Client struct {
	base    *url.URL
	http    *http.Client
	timeout time.Duration
}

// New returns a client for the server at base. The given HTTP client supplies
// TLS and credentials; nil is a default client. Redirects are not followed and
// its Timeout is not used: every call is bounded by its context and timeout.
func New(base string, hc *http.Client, timeout time.Duration) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, ErrInvalidURL
	}
	var c http.Client
	if hc != nil {
		c = *hc
	}
	c.Timeout = 0
	c.Jar = nil
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirect }
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.RawPath = ""
	return &Client{base: u, http: &c, timeout: timeout}, nil
}

func (c *Client) request(ctx context.Context, method, path string, query url.Values, accept, contentType string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("kubernetes: encode request: %w", err)
		}
		r = bytes.NewReader(data)
	}
	u := *c.base
	u.Path += path
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), r)
	if err != nil {
		return nil, fmt.Errorf("kubernetes: %s %s: %w", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if accept == "" {
		accept = "application/json, */*"
	}
	req.Header.Set("Accept", accept)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("kubernetes: %s %s: %w", method, path, err)
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return res, nil
	}
	defer drain(res)
	e := &APIError{Op: method + " " + path, Status: res.StatusCode}
	var s struct {
		Reason  string `json:"reason"`
		Message string `json:"message"`
	}
	data, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if json.Unmarshal(data, &s) == nil && s.Message != "" {
		e.Reason, e.Message = Clean(s.Reason), Clean(s.Message)
	} else {
		e.Message = Clean(string(data))
	}
	return nil, e
}

func drain(res *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	_ = res.Body.Close()
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, contentType string, body, out any) error {
	return c.doAccept(ctx, method, path, query, "", contentType, body, out)
}

func (c *Client) doAccept(ctx context.Context, method, path string, query url.Values, accept, contentType string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	res, err := c.request(ctx, method, path, query, accept, contentType, body)
	if err != nil {
		return err
	}
	defer drain(res)
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		return fmt.Errorf("kubernetes: %s %s: %w", method, path, err)
	}
	if len(data) > maxResponse {
		return fmt.Errorf("%w: %s %s", ErrTooLarge, method, path)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%w: %s %s: %w", errMalformed, method, path, err)
	}
	return nil
}

// Get reads the object at path into out.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, "", nil, out)
}

// Create posts body to the collection at path. An object that exists gives an
// error that [IsExists] matches; nothing is retried.
func (c *Client) Create(ctx context.Context, path string, body, out any) error {
	return c.do(ctx, http.MethodPost, path, nil, "application/json", body, out)
}

// Patch merges body into the object at path.
func (c *Client) Patch(ctx context.Context, path string, body any) error {
	return c.do(ctx, http.MethodPatch, path, nil, "application/merge-patch+json", body, nil)
}

// Delete removes the object at path if it still has the UID. A grace of less
// than zero leaves it to the server. An object that is gone is no error; one
// with another UID gives an error that [IsConflict] matches.
func (c *Client) Delete(ctx context.Context, path, uid string, grace int) error {
	_, err := c.DeleteFound(ctx, path, uid, grace, nil)
	return err
}

// DeleteFound is Delete, and reports whether the object was there. out, which
// may be nil, receives the object as the server answers with it.
func (c *Client) DeleteFound(ctx context.Context, path, uid string, grace int, out any) (bool, error) {
	opts := map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Background"}
	if uid != "" {
		opts["preconditions"] = map[string]any{"uid": uid}
	}
	if grace >= 0 {
		opts["gracePeriodSeconds"] = grace
	}
	err := c.do(ctx, http.MethodDelete, path, nil, "application/json", opts, out)
	if IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

type page struct {
	Metadata struct {
		ResourceVersion string `json:"resourceVersion"`
		Continue        string `json:"continue"`
	} `json:"metadata"`
	Items []json.RawMessage `json:"items"`
}

// metadataOnly asks for the metadata of the objects of a collection and nothing
// of what is in them.
const metadataOnly = "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1"

// List reads every page of the collection at path. selector is a label
// selector or empty.
func List[T any](ctx context.Context, c *Client, path, selector string) ([]T, error) {
	return list[T](ctx, c, path, selector, "")
}

// ListMetadata is List without the contents of the objects: T takes their
// metadata only. What other parties put into a collection, such as large
// ConfigMaps, does not make it too large to read.
func ListMetadata[T any](ctx context.Context, c *Client, path, selector string) ([]T, error) {
	return list[T](ctx, c, path, selector, metadataOnly)
}

// list reads pages of pageSize objects, and smaller ones where a page is over
// the bound.
func list[T any](ctx context.Context, c *Client, path, selector, accept string) ([]T, error) {
	var all []T
	next := ""
	limit := pageSize
	for pages := 0; pages < maxPages; {
		q := url.Values{"limit": {strconv.Itoa(limit)}}
		if selector != "" {
			q.Set("labelSelector", selector)
		}
		if next != "" {
			q.Set("continue", next)
		}
		var p page
		err := c.doAccept(ctx, http.MethodGet, path, q, accept, "", nil, &p)
		if errors.Is(err, ErrTooLarge) && limit > 1 {
			limit = max(1, limit/4)
			continue
		}
		if err != nil {
			return nil, err
		}
		pages++
		for _, raw := range p.Items {
			var v T
			if err := json.Unmarshal(raw, &v); err != nil {
				return nil, fmt.Errorf("%w: list %s: %w", errMalformed, path, err)
			}
			all = append(all, v)
		}
		if next = p.Metadata.Continue; next == "" {
			return all, nil
		}
	}
	return nil, fmt.Errorf("%w: list %s has too many pages", ErrTooLarge, path)
}

// Raw writes at most limit bytes of the response of a GET to w, such as the
// log of a Pod.
func (c *Client) Raw(ctx context.Context, path string, query url.Values, w io.Writer, limit int64) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	res, err := c.request(ctx, http.MethodGet, path, query, "", "", nil)
	if err != nil {
		return err
	}
	defer drain(res)
	if _, err := io.Copy(w, io.LimitReader(res.Body, limit)); err != nil {
		return fmt.Errorf("kubernetes: read %s: %w", path, err)
	}
	return nil
}

// watchFailures is how many watches in a row may fail before Watch gives up.
const watchFailures = 3

// Watch calls changed for every change of the collection at path, and also
// whenever changes may have been missed: after it starts to watch again
// because the server ended the stream or no longer has the resource version.
// It returns when ctx ends, or when it cannot watch any more. retry waits
// between attempts and returns false when ctx ends.
func (c *Client) Watch(ctx context.Context, path string, query url.Values, changed func(), retry func(context.Context) bool) error {
	version, failures := "", 0
	for ctx.Err() == nil {
		err := c.watchOnce(ctx, path, query, &version, changed)
		if ctx.Err() != nil {
			break
		}
		switch {
		case err == nil:
			failures = 0
		case errors.Is(err, errExpired):
			// A new list, and whatever happened in between is unknown.
			version = ""
		default:
			failures++
			if failures >= watchFailures {
				return err
			}
			version = ""
		}
		if !retry(ctx) {
			break
		}
	}
	return fmt.Errorf("kubernetes: watch %s: %w", path, ctx.Err())
}

func (c *Client) watchOnce(ctx context.Context, path string, query url.Values, version *string, changed func()) error {
	q := url.Values{}
	maps.Copy(q, query)
	if *version == "" {
		var p page
		l := url.Values{"limit": {"1"}}
		maps.Copy(l, query)
		if err := c.do(ctx, http.MethodGet, path, l, "", nil, &p); err != nil {
			return err
		}
		*version = p.Metadata.ResourceVersion
		// Anything may have changed since the caller last looked.
		changed()
	}
	q.Set("watch", "true")
	q.Set("allowWatchBookmarks", "true")
	q.Set("resourceVersion", *version)
	q.Set("timeoutSeconds", "240")
	// A server that goes silent must not hold the watch forever.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	res, err := c.request(ctx, http.MethodGet, path, q, "", "", nil)
	if err != nil {
		if status(err, http.StatusGone) {
			return errExpired
		}
		return err
	}
	defer func() { _ = res.Body.Close() }()
	limited := &io.LimitedReader{R: res.Body, N: maxEvent}
	d := json.NewDecoder(limited)
	for {
		var ev struct {
			Type   string `json:"type"`
			Object struct {
				Code     int `json:"code"`
				Metadata struct {
					ResourceVersion string `json:"resourceVersion"`
				} `json:"metadata"`
			} `json:"object"`
		}
		if err := d.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) && limited.N > 0 {
				return nil // the server ended the watch
			}
			return fmt.Errorf("kubernetes: watch %s: %w", path, err)
		}
		limited.N = maxEvent
		if ev.Type == "ERROR" {
			if ev.Object.Code == http.StatusGone {
				return errExpired
			}
			return fmt.Errorf("%w: watch %s: error event %d", errMalformed, path, ev.Object.Code)
		}
		if v := ev.Object.Metadata.ResourceVersion; v != "" {
			*version = v
		}
		if ev.Type != "BOOKMARK" {
			changed()
		}
	}
}
