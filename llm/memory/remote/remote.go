package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/llm/memory"
)

// Error codes the handler uses beyond the apperr built-ins.
const (
	// CodeForbiddenPath carries [memory.ErrForbiddenPath] (422).
	CodeForbiddenPath apperr.Code = "forbidden_path"
	// CodeSecret carries [memory.ErrSecret] (422).
	CodeSecret apperr.Code = "secret_in_content"
	// CodeTooLarge carries [memory.ErrTooLarge] (413).
	CodeTooLarge apperr.Code = "too_large"
)

// DefaultMaxBodyBytes is the default request and response body limit.
const DefaultMaxBodyBytes = 96 << 20

// Authorizer decides whether r may read (write false) or commit to (write
// true) scope. It returns nil to allow. An error matching
// apperr.ErrUnauthenticated answers 401; any other error answers 403.
type Authorizer func(r *http.Request, scope memory.Scope, write bool) error

// CheckoutRequest is the body of POST /checkout.
type CheckoutRequest struct {
	Scope string   `json:"scope"`
	Rev   string   `json:"rev,omitempty"`
	Have  []string `json:"have,omitempty"`
}

// CommitRequest is the body of POST /commit.
type CommitRequest struct {
	Scope   string          `json:"scope"`
	Base    string          `json:"base,omitempty"`
	Changes []memory.Change `json:"changes"`
	Meta    memory.Meta     `json:"meta"`
}

type handler struct {
	repo memory.Repository
	auth Authorizer
	max  int64
	pw   apperr.ProblemWriter
}

// HandlerOption configures [NewHandler].
type HandlerOption func(*handler)

// WithMaxBodyBytes caps request bodies (default [DefaultMaxBodyBytes]).
func WithMaxBodyBytes(n int64) HandlerOption { return func(h *handler) { h.max = n } }

// WithLogger logs 5xx responses (default: none).
func WithLogger(l *slog.Logger) HandlerOption { return func(h *handler) { h.pw.Logger = l } }

// NewHandler returns the HTTP API for repo. Mount it under any prefix with
// [http.StripPrefix]. It panics when repo or auth is nil: authorization is
// required.
func NewHandler(repo memory.Repository, auth Authorizer, opts ...HandlerOption) http.Handler {
	if repo == nil || auth == nil {
		panic("remote: NewHandler needs a repository and an Authorizer")
	}
	h := &handler{repo: repo, auth: auth, max: DefaultMaxBodyBytes}
	h.pw.Status = status
	for _, o := range opts {
		o(h)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /checkout", h.checkout)
	mux.HandleFunc("POST /commit", h.commit)
	return mux
}

func status(c apperr.Code) int {
	switch c {
	case CodeForbiddenPath, CodeSecret:
		return http.StatusUnprocessableEntity
	case CodeTooLarge:
		return http.StatusRequestEntityTooLarge
	default:
		return 0
	}
}

// classify turns a memory error into an apperr error with a safe message.
func classify(err error) error {
	switch {
	case errors.Is(err, memory.ErrNotFound):
		return apperr.Wrap(apperr.CodeNotFound, err, "%s", err.Error())
	case errors.Is(err, memory.ErrForbiddenPath):
		return apperr.Wrap(CodeForbiddenPath, err, "%s", err.Error())
	case errors.Is(err, memory.ErrSecret):
		return apperr.Wrap(CodeSecret, err, "%s", err.Error())
	case errors.Is(err, memory.ErrTooLarge):
		return apperr.Wrap(CodeTooLarge, err, "%s", err.Error())
	case errors.Is(err, memory.ErrBusy):
		return apperr.Wrap(apperr.CodeUnavailable, err, "%s", err.Error())
	case errors.Is(err, memory.ErrInvalidScope), errors.Is(err, memory.ErrInvalidOption),
		errors.Is(err, memory.ErrInvalidContent), errors.Is(err, memory.ErrInvalidNote):
		return apperr.Wrap(apperr.CodeInvalid, err, "%s", err.Error())
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	}
	return apperr.Wrap(apperr.CodeInternal, err, "internal error")
}

func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	_ = h.pw.Write(w, r, err)
}

func (h *handler) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	body := http.MaxBytesReader(w, r.Body, h.max)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			h.fail(w, r, apperr.New(CodeTooLarge, "request body over %d bytes", h.max))
			return false
		}
		h.fail(w, r, apperr.New(apperr.CodeInvalid, "invalid JSON body"))
		return false
	}
	return true
}

func (h *handler) authorize(w http.ResponseWriter, r *http.Request, scope string, write bool) (memory.Scope, bool) {
	sc, err := memory.ParseScope(scope)
	if err != nil {
		h.fail(w, r, classify(err))
		return nil, false
	}
	if err := h.auth(r, sc, write); err != nil {
		if errors.Is(err, apperr.ErrUnauthenticated) {
			h.fail(w, r, apperr.New(apperr.CodeUnauthenticated, "authentication required"))
		} else {
			h.fail(w, r, apperr.New(apperr.CodeForbidden, "access to %s denied", sc))
		}
		return nil, false
	}
	return sc, true
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (h *handler) checkout(w http.ResponseWriter, r *http.Request) {
	var req CheckoutRequest
	if !h.decode(w, r, &req) {
		return
	}
	sc, ok := h.authorize(w, r, req.Scope, false)
	if !ok {
		return
	}
	t, err := h.repo.Checkout(r.Context(), sc, req.Rev, req.Have)
	if err != nil {
		h.fail(w, r, classify(err))
		return
	}
	reply(w, t)
}

func (h *handler) commit(w http.ResponseWriter, r *http.Request) {
	var req CommitRequest
	if !h.decode(w, r, &req) {
		return
	}
	sc, ok := h.authorize(w, r, req.Scope, true)
	if !ok {
		return
	}
	res, err := h.repo.Commit(r.Context(), sc, req.Base, req.Changes, req.Meta)
	if err != nil {
		h.fail(w, r, classify(err))
		return
	}
	reply(w, res)
}

// Client is a [memory.Repository] over the HTTP API. Create it with
// [NewClient]. It is safe for concurrent use.
type Client struct {
	base string
	hc   *http.Client
	edit func(*http.Request) error
	max  int64
}

// ClientOption configures [NewClient].
type ClientOption func(*Client)

// WithHTTPClient sets the HTTP client (default [http.DefaultClient]).
func WithHTTPClient(hc *http.Client) ClientOption { return func(c *Client) { c.hc = hc } }

// WithRequestEditor sets a function that edits every request before it is
// sent, typically to add credentials. An error aborts the request.
func WithRequestEditor(fn func(*http.Request) error) ClientOption {
	return func(c *Client) { c.edit = fn }
}

// WithMaxResponseBytes caps response bodies (default
// [DefaultMaxBodyBytes]).
func WithMaxResponseBytes(n int64) ClientOption { return func(c *Client) { c.max = n } }

// NewClient returns a client for the API at baseURL (an absolute http or
// https URL; the endpoints are appended to it). It returns an error wrapping
// [memory.ErrInvalidOption] for an invalid URL or option.
func NewClient(baseURL string, opts ...ClientOption) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%w: base URL %q", memory.ErrInvalidOption, baseURL)
	}
	c := &Client{base: strings.TrimSuffix(baseURL, "/"), hc: http.DefaultClient, max: DefaultMaxBodyBytes}
	for _, o := range opts {
		o(c)
	}
	if c.hc == nil || c.max <= 0 {
		return nil, fmt.Errorf("%w: client option", memory.ErrInvalidOption)
	}
	return c, nil
}

// Checkout implements [memory.Repository].
func (c *Client) Checkout(ctx context.Context, scope memory.Scope, rev string, have []string) (*memory.Tree, error) {
	var t memory.Tree
	if err := c.call(ctx, "/checkout", CheckoutRequest{Scope: scope.String(), Rev: rev, Have: have}, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// Commit implements [memory.Repository].
func (c *Client) Commit(ctx context.Context, scope memory.Scope, base string, changes []memory.Change, m memory.Meta) (*memory.Result, error) {
	var res memory.Result
	if err := c.call(ctx, "/commit", CommitRequest{Scope: scope.String(), Base: base, Changes: changes, Meta: m}, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (c *Client) call(ctx context.Context, endpoint string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("remote: encode request: %w", err)
	}
	//nolint:gosec // G704: the URL is the caller's configured base URL plus a fixed endpoint
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("remote: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.edit != nil {
		if err := c.edit(req); err != nil {
			return fmt.Errorf("remote: edit request: %w", err)
		}
	}
	resp, err := c.hc.Do(req) //nolint:gosec // G704: see above
	if err != nil {
		return fmt.Errorf("remote: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, c.max+1))
	if err != nil {
		return fmt.Errorf("remote: read response: %w", err)
	}
	if int64(len(data)) > c.max {
		return fmt.Errorf("%w: response over %d bytes", memory.ErrTooLarge, c.max)
	}
	if resp.StatusCode != http.StatusOK {
		var p apperr.Problem
		if json.Unmarshal(data, &p) != nil || p.Status == 0 {
			p.Status = resp.StatusCode
		}
		return unclassify(p.Err())
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("remote: decode response: %w", err)
	}
	return nil
}

// unclassify maps a problem back to the memory sentinel errors.
func unclassify(e *apperr.Error) error {
	var sentinel error
	switch e.Code {
	case apperr.CodeNotFound:
		sentinel = memory.ErrNotFound
	case CodeForbiddenPath:
		sentinel = memory.ErrForbiddenPath
	case CodeSecret:
		sentinel = memory.ErrSecret
	case CodeTooLarge:
		sentinel = memory.ErrTooLarge
	case apperr.CodeUnavailable:
		sentinel = memory.ErrBusy
	case apperr.CodeInvalid:
		sentinel = memory.ErrInvalidOption
	default:
		return fmt.Errorf("remote: %w", e)
	}
	return fmt.Errorf("remote: %w (%w)", sentinel, e)
}
