package humakit

import (
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-x/apperr"
)

// ProblemError is an RFC 9457 problem document that is also a huma
// StatusError, so a handler can return it and huma writes it with its status
// and headers. Make one with [Problem]. Its JSON shape is the one
// [apperr.Problem] encodes, with the members added by
// [ProblemError.SetExtension]. A ProblemError must not be modified once it is
// shared between goroutines.
type ProblemError struct {
	// Type is a URI reference that identifies the problem type.
	Type string `json:"type" doc:"URI identifying the problem type"`
	// Title is the status's reason phrase.
	Title string `json:"title"`
	// Status is the HTTP status code.
	Status int `json:"status"`
	// Code is the stable machine-readable error code.
	Code string `json:"code" doc:"Stable machine-readable error code"`
	// Detail explains this occurrence and is safe to show to clients.
	Detail string `json:"detail,omitempty"`
	// Instance identifies this occurrence.
	Instance string `json:"instance,omitempty"`
	// Errors lists per-field problems.
	Errors []apperr.FieldError `json:"errors,omitempty"`
	// Extensions holds further members, written at the top level of the body;
	// add them with [ProblemError.SetExtension].
	//
	// The embed tag option needs Go's default encoding/json implementation
	// (not GOEXPERIMENT=nojsonv2).
	Extensions Extensions `json:",embed" cbor:"-" hidden:"true"`

	headers http.Header
}

// Error returns the detail, or the title when there is no detail.
func (p *ProblemError) Error() string {
	if p.Detail != "" {
		return p.Detail
	}
	return p.Title
}

// GetStatus returns the HTTP status.
func (p *ProblemError) GetStatus() int { return p.Status }

// ContentType makes huma answer with application/problem+json for JSON
// responses.
func (p *ProblemError) ContentType(string) string { return "application/problem+json" }

// GetHeaders returns the response headers: Retry-After when the error asked
// for one and Cache-Control: no-store. The result must not be modified.
func (p *ProblemError) GetHeaders() http.Header { return p.headers }

// Problem returns the [*ProblemError] for err, built like
// [apperr.ProblemWriter.Problem]: the code, message, fields and retry delay of
// the [*apperr.Error] in the chain, and a generic message for any other
// error, so internal details never reach the client. An error that already is
// a [*ProblemError] is returned as it is; a nil err gives an internal error.
//
// Problem does not log: log the cause in the handler before returning it.
func Problem(err error) *ProblemError {
	return problemWith(&apperr.ProblemWriter{}, err)
}

func problemWith(pw *apperr.ProblemWriter, err error) *ProblemError {
	if pe, ok := errors.AsType[*ProblemError](err); ok {
		return pe
	}
	return fromApperr(pw.Problem(err))
}

func fromApperr(p *apperr.Problem) *ProblemError {
	h := http.Header{"Cache-Control": {"no-store"}}
	if p.RetryAfter > 0 {
		secs := (p.RetryAfter + time.Second - 1) / time.Second
		h.Set("Retry-After", strconv.FormatInt(int64(secs), 10))
	}
	return &ProblemError{
		Type: p.Type, Title: p.Title, Status: p.Status, Code: string(p.Code),
		Detail: p.Detail, Instance: p.Instance, Errors: p.Errors, headers: h,
	}
}

// InstallOption configures [Install].
type InstallOption func(*installConfig)

type installConfig struct {
	pw *apperr.ProblemWriter
}

// WithProblemWriter makes [Install] build problems with pw, for a problem type
// base URI, a custom status mapping or a default Retry-After. The writer's
// Logger, Envelope and body settings do not apply: huma writes the body. The
// default is a zero [apperr.ProblemWriter].
func WithProblemWriter(pw *apperr.ProblemWriter) InstallOption {
	return func(c *installConfig) { c.pw = pw }
}

// Install makes every error huma itself raises (request validation, unknown
// fields, body too large, ...) a [*ProblemError]: the code comes from
// [apperr.CodeForStatus], the field details of validation errors become
// Errors, and the message of a 5xx status is replaced by a generic one.
//
// Install sets huma's package-level NewError, because huma offers no per-API
// hook for it, so it changes every huma API in the process. The first call
// sets that variable, which huma reads without synchronization: make it at
// start-up, before serving. Later calls only replace the configuration.
// Install is safe to call concurrently, and the last call wins. It does not
// reassert itself: when the application replaces huma.NewError after the
// first Install, calling Install again does not undo that.
func Install(opts ...InstallOption) {
	var cfg installConfig
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.pw == nil {
		cfg.pw = &apperr.ProblemWriter{}
	}
	installed.Store(&cfg)
	installOnce.Do(func() {
		huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
			return problemWith(installed.Load().pw, humaError(status, msg, errs))
		}
	})
}

// huma.NewError is a process-wide variable, so what Install keeps for it is
// process-wide too.
var (
	installOnce sync.Once                     //nolint:gochecknoglobals // guards the one write of huma.NewError
	installed   atomic.Pointer[installConfig] //nolint:gochecknoglobals // configuration read by huma.NewError
)

// humaError converts a huma error into an apperr error.
func humaError(status int, msg string, errs []error) error {
	code := apperr.CodeForStatus(status)
	if status >= http.StatusInternalServerError || code == "" {
		return apperr.New(apperr.CodeInternal, "internal error")
	}
	e := apperr.New(code, "%s", msg)
	for _, err := range errs {
		var d huma.ErrorDetailer
		switch {
		case err == nil:
		case errors.As(err, &d):
			if det := d.ErrorDetail(); det != nil {
				e.Fields = append(e.Fields, apperr.FieldError{Field: det.Location, Message: det.Message})
			}
		default:
			e.Fields = append(e.Fields, apperr.FieldError{Message: err.Error()})
		}
	}
	return e
}
