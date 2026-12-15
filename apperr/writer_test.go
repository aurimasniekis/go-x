package apperr_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
)

func TestProblemWriterProblem(t *testing.T) {
	t.Parallel()

	fields := []apperr.FieldError{{Field: "name", Message: "is required"}}
	tests := []struct {
		name string
		pw   apperr.ProblemWriter
		err  error
		want apperr.Problem
	}{
		{
			"app error",
			apperr.ProblemWriter{},
			fmt.Errorf("handler: %w", apperr.Wrap(apperr.CodeNotFound, errors.New("sql: no rows"), "no such widget")),
			apperr.Problem{Type: "about:blank", Title: "Not Found", Status: 404, Code: apperr.CodeNotFound, Detail: "no such widget"},
		},
		{
			"plain error is hidden",
			apperr.ProblemWriter{},
			errors.New("dial tcp: secret host"),
			apperr.Problem{Type: "about:blank", Title: "Internal Server Error", Status: 500, Code: apperr.CodeInternal, Detail: "internal error"},
		},
		{
			"nil error",
			apperr.ProblemWriter{},
			nil,
			apperr.Problem{Type: "about:blank", Title: "Internal Server Error", Status: 500, Code: apperr.CodeInternal, Detail: "internal error"},
		},
		{
			"canceled",
			apperr.ProblemWriter{},
			context.Canceled,
			apperr.Problem{Type: "about:blank", Title: "Client Closed Request", Status: 499, Code: apperr.CodeCanceled, Detail: "request canceled"},
		},
		{
			"deadline",
			apperr.ProblemWriter{},
			fmt.Errorf("q: %w", context.DeadlineExceeded),
			apperr.Problem{Type: "about:blank", Title: "Gateway Timeout", Status: 504, Code: apperr.CodeDeadlineExceeded, Detail: "deadline exceeded"},
		},
		{
			"validation with type base",
			apperr.ProblemWriter{TypeBase: "https://example.com/errors#"},
			&apperr.Error{Code: apperr.CodeInvalid, Message: "invalid", Fields: fields},
			apperr.Problem{
				Type: "https://example.com/errors#validation_failed", Title: "Unprocessable Entity", Status: 422,
				Code: apperr.CodeInvalid, Detail: "invalid", Errors: fields,
			},
		},
		{
			"custom status mapping",
			apperr.ProblemWriter{Status: func(c apperr.Code) int {
				if c == "session_expired" {
					return http.StatusUnauthorized
				}
				return 0
			}},
			apperr.New("session_expired", "sign in again"),
			apperr.Problem{Type: "about:blank", Title: "Unauthorized", Status: 401, Code: "session_expired", Detail: "sign in again"},
		},
		{
			"custom mapping falls back",
			apperr.ProblemWriter{Status: func(apperr.Code) int { return 0 }},
			apperr.New(apperr.CodeForbidden, "no"),
			apperr.Problem{Type: "about:blank", Title: "Forbidden", Status: 403, Code: apperr.CodeForbidden, Detail: "no"},
		},
		{
			"default retry-after",
			apperr.ProblemWriter{RetryAfter: 5 * time.Second},
			apperr.New(apperr.CodeRateLimited, "slow down"),
			apperr.Problem{
				Type: "about:blank", Title: "Too Many Requests", Status: 429, Code: apperr.CodeRateLimited,
				Detail: "slow down", RetryAfter: 5 * time.Second,
			},
		},
		{
			"error retry-after wins",
			apperr.ProblemWriter{RetryAfter: 5 * time.Second},
			&apperr.Error{Code: apperr.CodeUnavailable, Message: "busy", RetryAfter: time.Second},
			apperr.Problem{
				Type: "about:blank", Title: "Service Unavailable", Status: 503, Code: apperr.CodeUnavailable,
				Detail: "busy", RetryAfter: time.Second,
			},
		},
		{
			"no default retry-after on other statuses",
			apperr.ProblemWriter{RetryAfter: 5 * time.Second},
			apperr.New(apperr.CodeConflict, "taken"),
			apperr.Problem{Type: "about:blank", Title: "Conflict", Status: 409, Code: apperr.CodeConflict, Detail: "taken"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.pw.Problem(tt.err); !reflect.DeepEqual(*got, tt.want) {
				t.Errorf("Problem() =\n%#v\nwant\n%#v", *got, tt.want)
			}
		})
	}
}

func TestProblemWriterFieldsAreCopied(t *testing.T) {
	t.Parallel()

	e := &apperr.Error{Code: apperr.CodeInvalid, Fields: []apperr.FieldError{{Field: "a", Message: "b"}}}
	var pw apperr.ProblemWriter
	p := pw.Problem(e)
	p.Errors[0].Message = "changed"
	if e.Fields[0].Message != "b" {
		t.Error("Problem shares Fields with the error")
	}
}

func TestProblemWriterWrite(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		pw       apperr.ProblemWriter
		err      error
		wantBody string
	}{
		{
			"problem json",
			apperr.ProblemWriter{},
			apperr.New(apperr.CodeNotFound, "no such widget"),
			`{"type":"about:blank","title":"Not Found","status":404,"detail":"no such widget","code":"not_found"}`,
		},
		{
			"envelope",
			apperr.ProblemWriter{Envelope: true},
			apperr.New(apperr.CodeNotFound, "no such widget"),
			`{"error":{"code":"not_found","message":"no such widget"}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/widgets/7", nil)
			if err := tt.pw.Write(rec, req, tt.err); err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != tt.wantBody {
				t.Errorf("body =\n%s\nwant\n%s", got, tt.wantBody)
			}
		})
	}
}

func TestWriteProblem(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	if err := apperr.WriteProblem(rec, nil, errors.New("boom")); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec.Result(), 500, apperr.ProblemMediaType, "")
	var p apperr.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if p.Detail != "internal error" || strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("body leaks or misses the generic detail: %s", rec.Body)
	}
}

func TestProblemWriterStatusOutOfRange(t *testing.T) {
	t.Parallel()

	for _, status := range []int{200, 302, 399, 600, -1} {
		var logs bytes.Buffer
		pw := apperr.ProblemWriter{
			Status: func(apperr.Code) int { return status },
			Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		}
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil)
		if err := pw.Write(rec, r, errors.New("secret db err")); err != nil {
			t.Fatal(err)
		}
		if rec.Code != 500 {
			t.Errorf("status %d: response code = %d, want 500", status, rec.Code)
		}
		var p apperr.Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		if p.Status != 500 || p.Title != "Internal Server Error" {
			t.Errorf("status %d: problem = %d %q", status, p.Status, p.Title)
		}
		out := logs.String()
		if !strings.Contains(out, "outside 400-599") || !strings.Contains(out, "request failed") {
			t.Errorf("status %d: log missing records: %s", status, out)
		}
	}
}

func TestProblemWriterLogs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		err     error
		withReq bool
		want    map[string]any
	}{
		{
			"internal error with request",
			errors.New("db: connection refused"),
			true,
			map[string]any{
				"level": "ERROR", "msg": "request failed", "code": "internal_error", "status": 500.0,
				"method": "POST", "path": "/widgets", "error": "db: connection refused",
			},
		},
		{
			"unavailable without request",
			apperr.Wrap(apperr.CodeUnavailable, errors.New("pool exhausted"), "try later"),
			false,
			map[string]any{
				"level": "ERROR", "msg": "request failed", "code": "unavailable", "status": 503.0,
				"error": "try later: pool exhausted",
			},
		},
		{
			"canceled is debug",
			context.Canceled,
			true,
			map[string]any{
				"level": "DEBUG", "msg": "request failed", "code": "canceled", "status": 499.0,
				"method": "POST", "path": "/widgets", "error": "context canceled",
			},
		},
		{
			"deadline exceeded is warn",
			context.DeadlineExceeded,
			true,
			map[string]any{
				"level": "WARN", "msg": "request failed", "code": "deadline_exceeded", "status": 504.0,
				"method": "POST", "path": "/widgets", "error": "context deadline exceeded",
			},
		},
		{"client error is not logged", apperr.New(apperr.CodeNotFound, "x"), true, nil},
		{"nil error", nil, false, map[string]any{"level": "ERROR", "msg": "request failed", "code": "internal_error", "status": 500.0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			h := slog.NewJSONHandler(&buf, &slog.HandlerOptions{
				Level: slog.LevelDebug,
				ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
					if a.Key == slog.TimeKey {
						return slog.Attr{}
					}
					return a
				},
			})
			pw := apperr.ProblemWriter{Logger: slog.New(h)}
			var req *http.Request
			if tt.withReq {
				req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/widgets", nil)
			}
			if err := pw.Write(httptest.NewRecorder(), req, tt.err); err != nil {
				t.Fatal(err)
			}
			if tt.want == nil {
				if buf.Len() != 0 {
					t.Errorf("logged %s", buf.String())
				}
				return
			}
			var got map[string]any
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
				t.Fatalf("log %q: %v", buf.String(), err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("log =\n%v\nwant\n%v", got, tt.want)
			}
		})
	}
}
