package apperr_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
)

// Match errors by code with the sentinels: errors.Is compares only the code,
// whatever the message, fields or cause.
func ExampleErrNotFound() {
	err := fmt.Errorf("load page: %w", apperr.New(apperr.CodeNotFound, "page %d does not exist", 7))

	fmt.Println(errors.Is(err, apperr.ErrNotFound))
	fmt.Println(errors.Is(err, apperr.ErrConflict))
	// Output:
	// true
	// false
}

// A service layer returns *apperr.Error values; every transport classifies
// them with CodeOf. The message is safe to show, the cause stays in logs.
func Example() {
	findWidget := func(id string) error {
		cause := fs.ErrNotExist // what the storage layer reported
		return apperr.Wrap(apperr.CodeNotFound, cause, "widget %s does not exist", id)
	}

	err := fmt.Errorf("handle request: %w", findWidget("w-7"))
	fmt.Println(apperr.CodeOf(err))
	fmt.Println(apperr.HTTPStatus(apperr.CodeOf(err)))
	fmt.Println(errors.Is(err, fs.ErrNotExist))
	// Output:
	// not_found
	// 404
	// true
}

// New builds an error with a code and a formatted message.
func ExampleNew() {
	err := apperr.New(apperr.CodeConflict, "name %q is taken", "web")
	fmt.Println(err.Code)
	fmt.Println(err)
	// Output:
	// conflict
	// name "web" is taken
}

// Wrap classifies a lower-level error. Its Error method shows the cause
// for logs; problem documents show only the message.
func ExampleWrap() {
	cause := errors.New("dial tcp 192.0.2.1:5432: connection refused")
	err := apperr.Wrap(apperr.CodeUnavailable, cause, "database unavailable")
	fmt.Println(err)
	fmt.Println(err.Message)
	// Output:
	// database unavailable: dial tcp 192.0.2.1:5432: connection refused
	// database unavailable
}

// WithRetryAfter returns a copy that asks the client to wait, sent as the
// Retry-After header. The original is unchanged, so it can be shared.
func ExampleError_WithRetryAfter() {
	throttled := apperr.New(apperr.CodeRateLimited, "too many sign-in attempts")

	rec := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/sessions", nil)
	_ = apperr.WriteProblem(rec, r, throttled.WithRetryAfter(30*time.Second))

	fmt.Println(rec.Code, rec.Header().Get("Retry-After"))
	fmt.Println(throttled.RetryAfter)
	// Output:
	// 429 30
	// 0s
}

// CodeOf classifies any error: the outermost code wins, context errors
// get their own codes and anything else is internal.
func ExampleCodeOf() {
	notFound := apperr.New(apperr.CodeNotFound, "no such widget")
	for _, err := range []error{
		notFound,
		fmt.Errorf("load: %w", notFound),
		apperr.Wrap(apperr.CodeUnavailable, notFound, "replica lagging"),
		fmt.Errorf("query: %w", context.Canceled),
		errors.New("unexpected"),
		nil,
	} {
		fmt.Printf("%q\n", apperr.CodeOf(err))
	}
	// Output:
	// "not_found"
	// "not_found"
	// "unavailable"
	// "canceled"
	// "internal_error"
	// ""
}

// Validation collects every field problem before failing, so a client can
// fix them all at once.
func ExampleValidation() {
	type input struct {
		Name string
		Port int
	}
	validate := func(in input) error {
		var v apperr.Validation
		v.Check(in.Name != "", "name", "is required")
		v.Check(in.Port > 0 && in.Port < 65536, "port", "must be between 1 and 65535, got %d", in.Port)
		return v.Err()
	}

	err := validate(input{Port: 70000})
	fmt.Println(err)
	e, _ := errors.AsType[*apperr.Error](err)
	for _, f := range e.Fields {
		fmt.Printf("%s: %s\n", f.Field, f.Message)
	}
	fmt.Println(validate(input{Name: "web", Port: 8080}))
	// Output:
	// name: is required (and 1 more problem)
	// name: is required
	// port: must be between 1 and 65535, got 70000
	// <nil>
}

// HTTPStatus maps codes to statuses; CodeForStatus goes the other way, for
// example for a response from another service.
func ExampleHTTPStatus() {
	fmt.Println(apperr.HTTPStatus(apperr.CodeInvalid))
	fmt.Println(apperr.HTTPStatus(apperr.CodePreconditionRequired))
	fmt.Println(apperr.CodeForStatus(http.StatusTooManyRequests))
	fmt.Println(apperr.CodeForStatus(http.StatusMethodNotAllowed))
	// Output:
	// 422
	// 428
	// rate_limited
	// method_not_allowed
}

// A ProblemWriter answers a request with an RFC 9457 problem document.
// TypeBase links each code to its documentation, and Status maps the
// application's own codes.
func ExampleProblemWriter_Write() {
	pw := &apperr.ProblemWriter{
		TypeBase: "https://example.com/errors#",
		Status: func(c apperr.Code) int {
			if c == "session_expired" {
				return http.StatusUnauthorized
			}
			return 0 // the default mapping
		},
	}
	handler := func(w http.ResponseWriter, r *http.Request) {
		err := apperr.New("session_expired", "confirm your password to continue")
		_ = pw.Write(w, r, err)
	}

	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequestWithContext(context.Background(), http.MethodDelete, "/account", nil))
	fmt.Println(rec.Code, rec.Header().Get("Content-Type"))
	fmt.Print(rec.Body)
	// Output:
	// 401 application/problem+json
	// {"type":"https://example.com/errors#session_expired","title":"Unauthorized","status":401,"detail":"confirm your password to continue","code":"session_expired"}
}

// Errors that are not *apperr.Error become a generic 500: the client never
// sees internal details. Set ProblemWriter.Logger to log them.
func ExampleWriteProblem() {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	_ = apperr.WriteProblem(rec, req, errors.New("pq: password authentication failed"))
	fmt.Print(rec.Body)
	// Output:
	// {"type":"about:blank","title":"Internal Server Error","status":500,"detail":"internal error","code":"internal_error"}
}

// Envelope selects the {"error":{...}} body instead of problem+json, with
// field problems under details. RetryAfter on 429 and 503 is sent as the
// Retry-After header.
func ExampleProblemWriter_envelope() {
	pw := &apperr.ProblemWriter{Envelope: true, RetryAfter: 2 * time.Second}

	var v apperr.Validation
	v.Add("email", "is not an email address")
	rec := httptest.NewRecorder()
	_ = pw.Write(rec, nil, v.Err())
	fmt.Print(rec.Body)

	rec = httptest.NewRecorder()
	_ = pw.Write(rec, nil, apperr.New(apperr.CodeRateLimited, "too many requests"))
	fmt.Println(rec.Code, rec.Header().Get("Retry-After"))
	// Output:
	// {"error":{"code":"validation_failed","message":"email: is not an email address","details":{"fields":[{"field":"email","message":"is not an email address"}]}}}
	// 429 2
}

// A client decodes a problem document it received and turns it back into
// an *apperr.Error, so it can branch on the same codes as the server.
func ExampleProblem_Err() {
	body := `{"type":"about:blank","title":"Conflict","status":409,"detail":"version 3 is stale","code":"precondition_failed","current":4}`

	var p apperr.Problem
	if err := json.NewDecoder(strings.NewReader(body)).Decode(&p); err != nil {
		fmt.Println(err)
		return
	}
	err := p.Err()
	fmt.Println(apperr.CodeOf(err), "-", err.Message)
	fmt.Println(p.Extensions["current"])
	// Output:
	// precondition_failed - version 3 is stale
	// 4
}
