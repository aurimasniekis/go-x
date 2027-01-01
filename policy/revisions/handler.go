package revisions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Defaults of [Handler].
const (
	// DefaultMaxWait is the longest a long poll is held.
	DefaultMaxWait = 30 * time.Second
	// DefaultRecheckInterval is how often a long poll reads the store when
	// nothing wakes it.
	DefaultRecheckInterval = time.Second
	// DefaultMaxWaiting is how many long polls one handler holds at a time.
	DefaultMaxWaiting = 1024
)

// Authorize decides whether the caller of r may do what it asks, and who it
// is. [Handler] calls it on every request, after it has checked the name, which
// r.PathValue("name") returns: r.Method is GET to read that document and POST
// to report about it. The ID it returns is the caller's [Follower.ID] and must
// not be empty. An error refuses the request; its text is not sent to the
// caller. It must be safe for concurrent use.
type Authorize func(r *http.Request) (id string, err error)

// HandlerOption configures [Handler].
type HandlerOption func(*handler) error

// WithMaxWait sets the longest a long poll is held, whatever the client asks
// for; the default is [DefaultMaxWait]. 0 turns long polling off. A negative
// duration is invalid.
func WithMaxWait(d time.Duration) HandlerOption {
	return func(h *handler) error {
		if d < 0 {
			return fmt.Errorf("%w: maximum wait is negative", ErrInvalidOption)
		}
		h.maxWait = d
		return nil
	}
}

// WithRecheckInterval sets how often a long poll reads the store when nothing
// wakes it; the default is [DefaultRecheckInterval]. It bounds how late a
// change is answered when every wake-up is lost, as for activations by another
// process. It must be positive.
func WithRecheckInterval(d time.Duration) HandlerOption {
	return func(h *handler) error {
		if d <= 0 {
			return fmt.Errorf("%w: recheck interval must be positive", ErrInvalidOption)
		}
		h.recheck = d
		return nil
	}
}

// WithMaxWaiting sets how many long polls the handler holds at a time; the
// default is [DefaultMaxWaiting]. A request past it is answered at once, as
// without a wait. There is no share per caller. It must not be negative.
func WithMaxWaiting(n int) HandlerOption {
	return func(h *handler) error {
		if n < 0 {
			return fmt.Errorf("%w: maximum of waiting requests is negative", ErrInvalidOption)
		}
		h.maxWaiting = n
		return nil
	}
}

// WithWaitClock sets the clock of the long polls; the default is
// [clock.System]. Times in the store come from [WithClock]. It must not be nil.
func WithWaitClock(c clock.Clock) HandlerOption {
	return func(h *handler) error {
		if c == nil {
			return fmt.Errorf("%w: clock must not be nil", ErrInvalidOption)
		}
		h.clock = c
		return nil
	}
}

// WithLogger sets where the handler logs what it answers with status 500. By
// default, and with nil, it logs nothing.
func WithLogger(l *slog.Logger) HandlerOption {
	return func(h *handler) error {
		if l != nil {
			h.log = l
		}
		return nil
	}
}

type handler struct {
	store      *Store
	authorize  Authorize
	maxWait    time.Duration
	recheck    time.Duration
	maxWaiting int
	clock      clock.Clock
	log        *slog.Logger

	slots  chan struct{} // one per long poll being held
	broken error
}

// Handler serves the active revisions of s to [Client]s and takes their
// reports. It serves any path: mount it where the base URL of the clients
// points. The document is named by the "name" query parameter.
//
// GET answers with the active revision, without its Author and Note, or with
// status 204 while the sequence and digest in the request are still the active
// ones. With a wait in the request it holds that answer back until there is
// something new, the wait ends ([WithMaxWait]) or the request is canceled. It
// looks again on [Store.Wake] and every [WithRecheckInterval], and asks
// authorize again before it answers a request it has held. POST stores a
// report under the ID that authorize returned; a report that names another ID
// is refused with status 403.
//
// With a nil store, a nil authorize or an invalid option the handler refuses
// every request with status 500. It does not limit the rate of requests, and
// long polls keep [http.Server.Shutdown] waiting for up to the maximum wait.
func Handler(s *Store, authorize func(r *http.Request) (id string, err error), opts ...HandlerOption) http.Handler {
	h := &handler{
		store: s, authorize: authorize,
		maxWait: DefaultMaxWait, recheck: DefaultRecheckInterval, maxWaiting: DefaultMaxWaiting,
		clock: clock.System(), log: slog.New(slog.DiscardHandler),
	}
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o(h); err != nil && h.broken == nil {
			h.broken = err
		}
	}
	switch {
	case s == nil:
		h.broken = fmt.Errorf("%w: nil store", ErrInvalidOption)
	case authorize == nil:
		h.broken = fmt.Errorf("%w: nil authorize", ErrInvalidOption)
	}
	h.slots = make(chan struct{}, max(h.maxWaiting, 0))
	return h
}

// ServeHTTP implements [http.Handler].
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A cached answer would confirm what may be gone.
	w.Header().Set("Cache-Control", "no-store")
	if h.broken != nil {
		h.fail(w, r, h.broken)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	q, err := parseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	r.SetPathValue("name", q.name)
	id, err := h.authorize(r)
	if err != nil || id == "" {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if r.Method == http.MethodPost {
		h.report(w, r, q.name, id)
		return
	}
	h.load(w, r, q, id)
}

type query struct {
	name string
	have Head
	wait time.Duration
}

// parseQuery refuses a repeated parameter, so that authorize and the handler
// cannot read different values.
func parseQuery(raw string) (query, error) {
	invalid := fmt.Errorf("%w: query", ErrInvalidOption)
	if len(raw) > maxQuerySize {
		return query{}, invalid
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return query{}, invalid
	}
	for _, v := range values {
		if len(v) != 1 {
			return query{}, invalid
		}
	}
	q := query{name: values.Get("name")}
	if err := checkName(q.name); err != nil {
		return query{}, err
	}
	if v := values.Get("sequence"); v != "" {
		if q.have.Sequence, err = strconv.ParseUint(v, 10, 64); err != nil {
			return query{}, invalid
		}
	}
	if q.have.Digest = values.Get("digest"); q.have.Digest != "" && !digestRE.MatchString(q.have.Digest) {
		return query{}, invalid
	}
	if v := values.Get("wait"); v != "" {
		if q.wait, err = time.ParseDuration(v); err != nil || q.wait < 0 {
			return query{}, invalid
		}
	}
	return q, nil
}

func (h *handler) load(w http.ResponseWriter, r *http.Request, q query, id string) {
	ctx := r.Context()
	// Before the first read, so that a change after it is not missed.
	woken, stop := h.store.waiters.subscribe(q.name)
	defer stop()
	rev, head, err := h.store.Load(ctx, q.name, q.have)

	wait := min(q.wait, h.maxWait)
	if wait > 0 && h.nothingNew(q.have, err) {
		select {
		case h.slots <- struct{}{}:
			defer func() { <-h.slots }()
			rev, head, err = h.await(ctx, q, woken, wait)
			if ctx.Err() != nil {
				return
			}
			// The wait can be long: the caller may have lost the right, and
			// any answer, "unchanged" too, would tell or confirm something.
			if again, aerr := h.authorize(r); aerr != nil || again != id {
				writeError(w, http.StatusForbidden, "forbidden")
				return
			}
		default:
		}
	}

	switch {
	case errors.Is(err, ErrUnchanged):
		w.Header().Set(headerUnchanged, unchangedValue(q.have.Sequence, q.have.Digest))
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, ErrNotActive):
		writeError(w, http.StatusNotFound, codeNotActive)
	case err != nil:
		if ctx.Err() == nil {
			h.fail(w, r, err)
		}
	default:
		writeJSON(w, http.StatusOK, snapshotBody{
			Name: q.name, Number: head.Number, Digest: head.Digest, Sequence: head.Sequence,
			ActivatedAt: sqlitedb.Millis(head.ActivatedAt), CreatedAt: sqlitedb.Millis(rev.CreatedAt),
			Content: rev.Content,
		})
	}
}

// nothingNew says whether a Load answer is worth waiting on: the caller has
// what is active, or has nothing and nothing is active.
func (h *handler) nothingNew(have Head, err error) bool {
	return errors.Is(err, ErrUnchanged) || (have.Sequence == 0 && errors.Is(err, ErrNotActive))
}

// await reads again on every wake-up and recheck until there is something new,
// and once more when the wait has ended.
func (h *handler) await(ctx context.Context, q query, woken <-chan struct{}, wait time.Duration) (Revision, Head, error) {
	deadline := h.clock.After(wait)
	recheck := h.clock.After(h.recheck)
	for ended := false; ; {
		select {
		case <-ctx.Done():
			return Revision{}, Head{}, fmt.Errorf("revisions: wait: %w", ctx.Err())
		case <-woken:
		case <-recheck:
			recheck = h.clock.After(h.recheck)
		case <-deadline:
			ended = true
		}
		rev, head, err := h.store.Load(ctx, q.name, q.have)
		if ended || !h.nothingNew(q.have, err) {
			return rev, head, err
		}
	}
}

func (h *handler) report(w http.ResponseWriter, r *http.Request, name, id string) {
	// A browser cannot send this type to another origin without asking first.
	if t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || t != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type")
		return
	}
	body, err := decodeReport(http.MaxBytesReader(w, r.Body, maxReportSize))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if body.ID != "" && body.ID != id {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	// The limit keeps the multiplication from overflowing.
	maxAge := time.Duration(-1)
	if body.MaxAgeMS <= MaxFollowerAge.Milliseconds() {
		maxAge = time.Duration(max(body.MaxAgeMS, 0)) * time.Millisecond
	}
	err = h.store.Report(r.Context(), Follower{
		ID: id, Name: name, Sequence: body.Sequence, Digest: body.Digest,
		Pending: body.Pending, MaxAge: maxAge, Error: body.Error,
	})
	switch {
	case errors.Is(err, ErrInvalidOption):
		writeError(w, http.StatusBadRequest, "invalid_request")
	case errors.Is(err, ErrFollowerLimit):
		writeError(w, http.StatusTooManyRequests, "follower_limit")
	case err != nil:
		h.fail(w, r, err)
	default:
		w.Header().Set(headerReported, "1")
		w.WriteHeader(http.StatusNoContent)
	}
}

// decodeReport reads exactly one JSON object.
func decodeReport(r io.Reader) (reportBody, error) {
	var body *reportBody
	dec := json.NewDecoder(r)
	if err := dec.Decode(&body); err != nil {
		return reportBody{}, fmt.Errorf("%w: report: %w", ErrInvalidOption, err)
	}
	if body == nil {
		return reportBody{}, fmt.Errorf("%w: report is null", ErrInvalidOption)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return reportBody{}, fmt.Errorf("%w: data after the report", ErrInvalidOption)
	}
	return *body, nil
}

func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	h.log.ErrorContext(r.Context(), "revisions: request failed", "method", r.Method, "error", err)
	writeError(w, http.StatusInternalServerError, "internal")
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, errorBody{Error: code})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// The status is sent: a failed write has nobody left to tell.
	_ = json.NewEncoder(w).Encode(v)
}
