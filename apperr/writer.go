package apperr

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"time"
)

// ProblemWriter turns errors into problem documents and writes them. The
// zero value is ready to use: about:blank problem types, the [HTTPStatus]
// mapping, no default Retry-After, problem+json bodies and no logging. A
// ProblemWriter is safe for concurrent use as long as its fields are not
// changed.
type ProblemWriter struct {
	// TypeBase, when set, makes each problem's type TypeBase followed by
	// its code, for example "https://example.com/errors#not_found", so
	// every code can link to its documentation. Empty means "about:blank".
	TypeBase string
	// Status maps a code to an HTTP status, for application-defined codes.
	// It returns 0 to fall back to [HTTPStatus], and otherwise must return an
	// error status from 400 to 599: any other value is a bug, so the response
	// becomes a 500 (with that title), logged to Logger like any 5xx.
	// Nil means HTTPStatus.
	Status func(Code) int
	// RetryAfter is sent as Retry-After on 429 and 503 responses whose
	// error sets no RetryAfter of its own. Zero sends none.
	RetryAfter time.Duration
	// Envelope, when true, makes [ProblemWriter.Write] send the
	// {"error":{...}} body ([Problem.WriteEnvelope]) instead of
	// problem+json.
	Envelope bool
	// Logger receives one "request failed" record for each response
	// [ProblemWriter.Write] sends with a 5xx status, with the code, status,
	// request method and path and the full error text, at ERROR level. Two
	// codes that do not mean a server failure log lower: [CodeCanceled]
	// (the client went away) at DEBUG, also when its status is below 500,
	// and [CodeDeadlineExceeded] at WARN. Nil logs nothing.
	Logger *slog.Logger
}

// Problem returns the problem document for err.
//
// When [CodeOf] finds an [*Error], the problem carries its code, Message as
// the detail, Fields as errors and RetryAfter. Any other error gets a
// generic detail ("internal error", "request canceled" or "deadline
// exceeded"), so internal details never reach the client. Status comes from
// [ProblemWriter.Status] or [HTTPStatus], Title is the status's reason
// phrase, and Type follows TypeBase. A nil err gives an internal error
// problem.
func (pw *ProblemWriter) Problem(err error) *Problem {
	return pw.problem(context.Background(), err)
}

func (pw *ProblemWriter) problem(ctx context.Context, err error) *Problem {
	code := CodeOf(err)
	if code == "" {
		code = CodeInternal
	}
	status := pw.status(ctx, code)
	p := &Problem{Type: "about:blank", Title: statusTitle(status), Status: status, Code: code}
	if pw.TypeBase != "" {
		p.Type = pw.TypeBase + string(code)
	}
	if e := find(err); e != nil {
		p.Detail = e.Message
		p.Errors = slices.Clone(e.Fields)
		p.RetryAfter = e.RetryAfter
	} else {
		p.Detail = genericDetail(code)
	}
	if p.RetryAfter <= 0 && (status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable) {
		p.RetryAfter = pw.RetryAfter
	}
	return p
}

// Write sends the problem for err (see [ProblemWriter.Problem]) as the
// response to r, as problem+json or, with Envelope set, as an
// {"error":{...}} body, and logs 5xx responses to Logger. r may be nil; the
// log record then has no method, path or request context. It returns the
// error from [Problem.Write] or [Problem.WriteEnvelope].
func (pw *ProblemWriter) Write(w http.ResponseWriter, r *http.Request, err error) error {
	ctx := context.Background() //nolint:contextcheck // r may be nil, and then there is no request context to inherit.
	if r != nil {
		ctx = r.Context()
	}
	p := pw.problem(ctx, err)
	if pw.Logger != nil && (p.Status >= http.StatusInternalServerError || p.Code == CodeCanceled) {
		pw.log(r, p, err)
	}
	if pw.Envelope {
		return p.WriteEnvelope(w)
	}
	return p.Write(w)
}

// WriteProblem sends the problem+json response for err with a zero
// [ProblemWriter]: see [ProblemWriter.Write].
func WriteProblem(w http.ResponseWriter, r *http.Request, err error) error {
	var pw ProblemWriter
	return pw.Write(w, r, err)
}

func (pw *ProblemWriter) status(ctx context.Context, code Code) int {
	if pw.Status != nil {
		if s := pw.Status(code); s != 0 {
			if e := errorStatus(s); e != s {
				pw.logBadStatus(ctx, code, s)
				return e
			}
			return s
		}
	}
	return HTTPStatus(code)
}

// logBadStatus reports a Status func result outside 400-599.
func (pw *ProblemWriter) logBadStatus(ctx context.Context, code Code, status int) {
	if pw.Logger == nil {
		return
	}
	pw.Logger.LogAttrs(ctx, slog.LevelError, "apperr: Status returned a value outside 400-599",
		slog.String("code", string(code)), slog.Int("status", status))
}

func (pw *ProblemWriter) log(r *http.Request, p *Problem, err error) {
	ctx := context.Background() //nolint:contextcheck // r may be nil, and then there is no request context to inherit.
	attrs := []slog.Attr{slog.String("code", string(p.Code)), slog.Int("status", p.Status)}
	if r != nil {
		ctx = r.Context()
		attrs = append(attrs, slog.String("method", r.Method))
		if r.URL != nil {
			attrs = append(attrs, slog.String("path", r.URL.Path))
		}
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	pw.Logger.LogAttrs(ctx, logLevel(p.Code), "request failed", attrs...)
}

// logLevel is the level of the "request failed" record: a canceled request
// is the client's doing and a deadline is not necessarily a fault of this
// server, so neither is an ERROR.
func logLevel(code Code) slog.Level {
	switch code {
	case CodeCanceled:
		return slog.LevelDebug
	case CodeDeadlineExceeded:
		return slog.LevelWarn
	default:
		return slog.LevelError
	}
}

// genericDetail is the detail sent for an error that is not an *Error.
func genericDetail(code Code) string {
	switch code {
	case CodeCanceled:
		return "request canceled"
	case CodeDeadlineExceeded:
		return "deadline exceeded"
	default:
		return "internal error"
	}
}
