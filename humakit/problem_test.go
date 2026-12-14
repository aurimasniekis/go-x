package humakit_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/humakit"
)

func TestProblem(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		err        error
		status     int
		code       string
		detail     string
		retryAfter string
	}{
		{"not found", apperr.New(apperr.CodeNotFound, "no such thing"), 404, "not_found", "no such thing", ""},
		{"invalid", apperr.New(apperr.CodeInvalid, "bad"), 422, "validation_failed", "bad", ""},
		{"precondition", apperr.New(apperr.CodePrecondition, "stale"), 412, "precondition_failed", "stale", ""},
		{"precondition required", apperr.New(apperr.CodePreconditionRequired, "need it"), 428, "precondition_required", "need it", ""},
		{"reauth", apperr.New(apperr.CodeReauthRequired, "sign in again"), 401, "reauth_required", "sign in again", ""},
		{"mfa", apperr.New(apperr.CodeMFARequired, "second factor"), 401, "mfa_required", "second factor", ""},
		{"wrapped", errors.Join(errors.New("ctx"), apperr.New(apperr.CodeForbidden, "no")), 403, "forbidden", "no", ""},
		{"retry after rounds up", &apperr.Error{Code: apperr.CodeRateLimited, Message: "slow", RetryAfter: 1500 * time.Millisecond}, 429, "rate_limited", "slow", "2"},
		{"unclassified is opaque", errors.New("secret SQL"), 500, "internal_error", "internal error", ""},
		{"nil", nil, 500, "internal_error", "internal error", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := humakit.Problem(tc.err)
			if p.GetStatus() != tc.status || p.Code != tc.code || p.Error() != tc.detail {
				t.Fatalf("got status=%d code=%q detail=%q", p.Status, p.Code, p.Error())
			}
			if got := p.GetHeaders().Get("Retry-After"); got != tc.retryAfter {
				t.Errorf("Retry-After = %q, want %q", got, tc.retryAfter)
			}
			if p.GetHeaders().Get("Cache-Control") != "no-store" || p.ContentType("") != "application/problem+json" {
				t.Errorf("headers = %v", p.GetHeaders())
			}
		})
	}
}

func TestProblemKeepsProblemError(t *testing.T) {
	t.Parallel()
	p := humakit.Problem(apperr.New(apperr.CodeNotFound, "x"))
	if got := humakit.Problem(errors.Join(errors.New("more"), p)); got != p {
		t.Error("an existing ProblemError was rebuilt")
	}
}

func TestProblemErrorTitle(t *testing.T) {
	t.Parallel()
	if got := (&humakit.ProblemError{Title: "Not Found"}).Error(); got != "Not Found" {
		t.Errorf("Error() = %q", got)
	}
}

type failInput struct {
	Kind string `path:"kind"`
}

type bodyInput struct {
	Body struct {
		Name string `json:"name" minLength:"3"`
	}
}

type emptyOutput struct{}

func newTestAPI(t *testing.T) humatest.TestAPI {
	t.Helper()
	_, api := humatest.New(t, huma.DefaultConfig("test", "1.0.0"))
	huma.Register(api, huma.Operation{OperationID: "fail", Method: http.MethodGet, Path: "/fail/{kind}"},
		func(_ context.Context, in *failInput) (*emptyOutput, error) {
			switch in.Kind {
			case "reauth":
				return nil, humakit.Problem(apperr.New(apperr.CodeReauthRequired, "confirm your password")) //nolint:contextcheck // Problem has no context to pass.
			case "mfa":
				return nil, humakit.Problem(apperr.New(apperr.CodeMFARequired, "complete MFA")) //nolint:contextcheck // Problem has no context to pass.
			case "limited":
				return nil, humakit.Problem(&apperr.Error{Code: apperr.CodeRateLimited, Message: "slow down", RetryAfter: time.Minute}) //nolint:contextcheck // Problem has no context to pass.
			}
			return nil, humakit.Problem(errors.New("boom")) //nolint:contextcheck // Problem has no context to pass.
		})
	huma.Register(api, huma.Operation{OperationID: "create", Method: http.MethodPost, Path: "/things"},
		func(_ context.Context, _ *bodyInput) (*emptyOutput, error) { return &emptyOutput{}, nil })
	return api
}

func TestProblemsThroughHuma(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind   string
		status int
		code   string
		header string
	}{
		{"reauth", 401, "reauth_required", ""},
		{"mfa", 401, "mfa_required", ""},
		{"limited", 429, "rate_limited", "60"},
		{"other", 500, "internal_error", ""},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			resp := newTestAPI(t).Get("/fail/" + tc.kind)
			if resp.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", resp.Code, tc.status, resp.Body)
			}
			if ct := resp.Header().Get("Content-Type"); ct != "application/problem+json" {
				t.Errorf("Content-Type = %q", ct)
			}
			if got := resp.Header().Get("Retry-After"); got != tc.header {
				t.Errorf("Retry-After = %q, want %q", got, tc.header)
			}
			var body humakit.ProblemError
			if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Code != tc.code || body.Status != tc.status {
				t.Errorf("body = %+v", body)
			}
		})
	}
}

func TestInstallConvertsHumaErrors(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t)
	resp := api.Post("/things", map[string]any{"name": "x"})
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d: %s", resp.Code, resp.Body)
	}
	var body humakit.ProblemError
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != "validation_failed" || len(body.Errors) != 1 || body.Errors[0].Field != "body.name" {
		t.Errorf("body = %+v", body)
	}

	if resp := api.Get("/nowhere"); resp.Code != http.StatusNotFound && resp.Code != http.StatusMethodNotAllowed {
		t.Errorf("unknown path status = %d", resp.Code)
	}
}

func TestHumaErrorConversion(t *testing.T) {
	t.Parallel()
	got := huma.NewError(http.StatusBadRequest, "bad", errors.New("plain"), &huma.ErrorDetail{Message: "m", Location: "query.x"}, nil)
	p, ok := got.(*humakit.ProblemError)
	if !ok {
		t.Fatalf("NewError returned %T", got)
	}
	if p.Code != "validation_failed" || len(p.Errors) != 2 || p.Errors[0].Field != "" || p.Errors[1].Field != "query.x" {
		t.Errorf("problem = %+v", p)
	}
	srv := huma.NewError(http.StatusBadGateway, "upstream said secret", errors.New("secret"))
	sp, ok := srv.(*humakit.ProblemError)
	if !ok {
		t.Fatalf("NewError returned %T", srv)
	}
	if sp.Detail != "internal error" || len(sp.Errors) != 0 || sp.Code != "internal_error" {
		t.Errorf("5xx problem = %+v", sp)
	}
}

//nolint:paralleltest // It changes huma's global NewError, then restores it.
func TestInstallOptions(t *testing.T) {
	defer humakit.Install()
	humakit.Install(humakit.WithProblemWriter(&apperr.ProblemWriter{TypeBase: "https://example.com/errors#"}))
	p, ok := huma.NewError(http.StatusNotFound, "gone").(*humakit.ProblemError)
	if !ok {
		t.Fatal("NewError did not return a ProblemError")
	}
	if p.Type != "https://example.com/errors#not_found" {
		t.Errorf("Type = %q", p.Type)
	}
}
