package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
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
	// CodeInvalidScope carries [memory.ErrInvalidScope] (422).
	CodeInvalidScope apperr.Code = "invalid_scope"
	// CodeInvalidContent carries [memory.ErrInvalidContent] (422).
	CodeInvalidContent apperr.Code = "invalid_content"
	// CodeInvalidNote carries [memory.ErrInvalidNote] (422).
	CodeInvalidNote apperr.Code = "invalid_note"
	// CodeCorrupt carries [memory.ErrCorrupt] (500).
	CodeCorrupt apperr.Code = "corrupt_object"
)

// revisionField names the problem field that carries a conflict's head
// revision; every other field of a conflict is a path (which always has an
// extension, so it never equals this).
const revisionField = "revision"

// DefaultMaxBodyBytes is the default request body limit of the handler: a
// commit of [memory.DefaultCommitBytes] of content, base64-encoded in JSON,
// plus room for paths and metadata.
const DefaultMaxBodyBytes = memory.DefaultCommitBytes*4/3 + 2<<20

// DefaultMaxResponseBytes is the default response body limit of the client:
// a checkout of a whole collection of [memory.DefaultCollectionBytes],
// base64-encoded in JSON, plus room for the file list.
const DefaultMaxResponseBytes = memory.DefaultCollectionBytes*4/3 + 8<<20

// Access is what a request wants to do with a scope.
type Access int

// Access levels. A commit asks for AccessWrite, and also for AccessPolicy
// when its [memory.Meta.Policy] is set.
const (
	// AccessRead is POST /checkout.
	AccessRead Access = iota + 1
	// AccessWrite is POST /commit.
	AccessWrite
	// AccessPolicy is a commit that may change files below
	// [memory.PolicyDir] (Meta.Policy set).
	AccessPolicy
)

// String returns "read", "write" or "policy".
func (a Access) String() string {
	switch a {
	case AccessRead:
		return "read"
	case AccessWrite:
		return "write"
	case AccessPolicy:
		return "policy"
	default:
		return "access(" + strconv.Itoa(int(a)) + ")"
	}
}

// Authorizer decides whether r may have access to scope. It returns nil to
// allow. An error matching apperr.ErrUnauthenticated answers 401; any other
// error answers 403.
type Authorizer func(r *http.Request, scope memory.Scope, access Access) error

// MetaFunc sets or checks a commit's metadata from the request, for
// example Author from the authenticated caller, before the commit runs. An
// error answers 403 (401 for apperr.ErrUnauthenticated).
type MetaFunc func(r *http.Request, scope memory.Scope, m *memory.Meta) error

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
	meta MetaFunc
	max  int64
	pw   apperr.ProblemWriter
}

// HandlerOption configures [NewHandler].
type HandlerOption func(*handler)

// WithMaxBodyBytes caps request bodies (default [DefaultMaxBodyBytes]).
func WithMaxBodyBytes(n int64) HandlerOption { return func(h *handler) { h.max = n } }

// WithLogger logs 5xx responses (default: none).
func WithLogger(l *slog.Logger) HandlerOption { return func(h *handler) { h.pw.Logger = l } }

// WithMeta sets a function that fills in or checks each commit's
// [memory.Meta] from the request. Without it, Author, Reason, Session and
// Key are what the client sent, so stamp Author from the authenticated
// caller here when the history should be trusted. A MetaFunc that turns
// Meta.Policy on makes the commit ask the Authorizer for [AccessPolicy]
// as well.
func WithMeta(fn MetaFunc) HandlerOption { return func(h *handler) { h.meta = fn } }

// NewHandler returns the HTTP API for repo. Mount it under any prefix with
// [http.StripPrefix], and wrap it in a timeout and a concurrency limit
// (each request can hold a commit's content several times in memory). It
// returns an error wrapping [memory.ErrInvalidOption] when repo or auth is
// nil (authorization is required) or the body limit is not positive.
func NewHandler(repo memory.Repository, auth Authorizer, opts ...HandlerOption) (http.Handler, error) {
	if repo == nil || auth == nil {
		return nil, fmt.Errorf("%w: NewHandler needs a repository and an Authorizer", memory.ErrInvalidOption)
	}
	h := &handler{repo: repo, auth: auth, max: DefaultMaxBodyBytes}
	h.pw.Status = status
	for _, o := range opts {
		o(h)
	}
	if h.max <= 0 {
		return nil, fmt.Errorf("%w: body limit %d", memory.ErrInvalidOption, h.max)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /checkout", h.checkout)
	mux.HandleFunc("POST /commit", h.commit)
	return mux, nil
}

func status(c apperr.Code) int {
	switch c {
	case CodeForbiddenPath, CodeSecret, CodeInvalidScope, CodeInvalidContent, CodeInvalidNote:
		return http.StatusUnprocessableEntity
	case CodeTooLarge:
		return http.StatusRequestEntityTooLarge
	case CodeCorrupt:
		return http.StatusInternalServerError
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
	case errors.Is(err, memory.ErrConflict):
		e := apperr.Wrap(apperr.CodeConflict, err, "%s", err.Error())
		if ce, ok := errors.AsType[*memory.ConflictError](err); ok {
			e.Fields = append(e.Fields, apperr.FieldError{Field: revisionField, Message: ce.Revision})
			for _, c := range ce.Conflicts {
				e.Fields = append(e.Fields, apperr.FieldError{Field: c.Path, Message: c.Version})
			}
		}
		return e
	case errors.Is(err, memory.ErrBusy):
		return apperr.Wrap(apperr.CodeUnavailable, err, "%s", err.Error())
	case errors.Is(err, memory.ErrInvalidScope):
		return apperr.Wrap(CodeInvalidScope, err, "%s", err.Error())
	case errors.Is(err, memory.ErrInvalidContent):
		return apperr.Wrap(CodeInvalidContent, err, "%s", err.Error())
	case errors.Is(err, memory.ErrInvalidNote):
		return apperr.Wrap(CodeInvalidNote, err, "%s", err.Error())
	case errors.Is(err, memory.ErrCorrupt):
		return apperr.Wrap(CodeCorrupt, err, "%s", err.Error())
	case errors.Is(err, memory.ErrInvalidOption):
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

func (h *handler) authorize(w http.ResponseWriter, r *http.Request, scope string, access ...Access) (memory.Scope, bool) {
	sc, err := memory.ParseScope(scope)
	if err != nil {
		h.fail(w, r, classify(err))
		return nil, false
	}
	for _, a := range access {
		if err := h.auth(r, sc, a); err != nil {
			h.deny(w, r, err, "%s access to %s denied", a, sc)
			return nil, false
		}
	}
	return sc, true
}

func (h *handler) deny(w http.ResponseWriter, r *http.Request, err error, format string, args ...any) {
	if errors.Is(err, apperr.ErrUnauthenticated) {
		h.fail(w, r, apperr.New(apperr.CodeUnauthenticated, "authentication required"))
		return
	}
	h.fail(w, r, apperr.New(apperr.CodeForbidden, format, args...))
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
	sc, ok := h.authorize(w, r, req.Scope, AccessRead)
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
	access := []Access{AccessWrite}
	if req.Meta.Policy {
		access = append(access, AccessPolicy)
	}
	sc, ok := h.authorize(w, r, req.Scope, access...)
	if !ok {
		return
	}
	if h.meta != nil {
		policy := req.Meta.Policy
		if err := h.meta(r, sc, &req.Meta); err != nil {
			h.deny(w, r, err, "commit to %s denied", sc)
			return
		}
		if req.Meta.Policy && !policy {
			// The MetaFunc turned Policy on: it needs policy access too.
			if _, ok := h.authorize(w, r, req.Scope, AccessPolicy); !ok {
				return
			}
		}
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

// WithHTTPClient sets the HTTP client (default: a zero [http.Client]). The
// client is copied and never follows redirects, so that credentials added
// by [WithRequestEditor] cannot leak to another host and a POST is never
// turned into a GET; a redirect is reported as an error.
func WithHTTPClient(hc *http.Client) ClientOption { return func(c *Client) { c.hc = hc } }

// WithRequestEditor sets a function that edits every request before it is
// sent, typically to add credentials. An error aborts the request.
func WithRequestEditor(fn func(*http.Request) error) ClientOption {
	return func(c *Client) { c.edit = fn }
}

// WithMaxResponseBytes caps response bodies (default
// [DefaultMaxResponseBytes]).
func WithMaxResponseBytes(n int64) ClientOption { return func(c *Client) { c.max = n } }

// NewClient returns a client for the API at baseURL (an absolute http or
// https URL; the endpoints are appended to it). It returns an error wrapping
// [memory.ErrInvalidOption] for an invalid URL or option.
func NewClient(baseURL string, opts ...ClientOption) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%w: base URL %q", memory.ErrInvalidOption, baseURL)
	}
	c := &Client{base: strings.TrimSuffix(baseURL, "/"), hc: &http.Client{}, max: DefaultMaxResponseBytes}
	for _, o := range opts {
		o(c)
	}
	if c.hc == nil || c.max <= 0 {
		return nil, fmt.Errorf("%w: client option", memory.ErrInvalidOption)
	}
	hc := *c.hc
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.hc = &hc
	return c, nil
}

// Checkout implements [memory.Repository].
func (c *Client) Checkout(ctx context.Context, scope memory.Scope, rev string, have []string) (*memory.Tree, error) {
	var t memory.Tree
	if err := c.call(ctx, "/checkout", CheckoutRequest{Scope: scope.String(), Rev: rev, Have: have}, &t); err != nil {
		return nil, err
	}
	for _, f := range t.Files {
		if f.Data == nil {
			continue
		}
		if h := sha256.Sum256(f.Data); hex.EncodeToString(h[:]) != f.Blob {
			return nil, fmt.Errorf("remote: %w: content of %q does not match its hash", memory.ErrCorrupt, f.Path)
		}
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
	case apperr.CodeConflict:
		// Only a 409 that carries the conflict body (the revision field) is a
		// *ConflictError: a bare 409, such as a proxy's, must not look like one
		// to a caller that retries from the revision it carries.
		ce := &memory.ConflictError{}
		found := false
		for _, f := range e.Fields {
			if f.Field == revisionField {
				ce.Revision = f.Message
				found = true
			} else {
				ce.Conflicts = append(ce.Conflicts, memory.PathConflict{Path: f.Field, Version: f.Message})
			}
		}
		if !found {
			return fmt.Errorf("remote: %w", e)
		}
		return fmt.Errorf("remote: %w (%w)", ce, e)
	case apperr.CodeUnavailable:
		sentinel = memory.ErrBusy
	case CodeInvalidScope:
		sentinel = memory.ErrInvalidScope
	case CodeInvalidContent:
		sentinel = memory.ErrInvalidContent
	case CodeInvalidNote:
		sentinel = memory.ErrInvalidNote
	case CodeCorrupt:
		sentinel = memory.ErrCorrupt
	case apperr.CodeInvalid:
		sentinel = memory.ErrInvalidOption
	default:
		return fmt.Errorf("remote: %w", e)
	}
	return fmt.Errorf("remote: %w (%w)", sentinel, e)
}
