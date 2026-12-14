package humakit_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/humakit"
)

func TestETag(t *testing.T) {
	t.Parallel()
	a := humakit.ETag(map[string]int{"v": 1})
	if a == "" || a[0] != '"' || a != humakit.ETag(map[string]int{"v": 1}) {
		t.Errorf("ETag = %q", a)
	}
	if a == humakit.ETag(map[string]int{"v": 2}) {
		t.Error("different values share a tag")
	}
	if got := humakit.ETag(make(chan int)); got != "" {
		t.Errorf("unencodable ETag = %q, want empty", got)
	}
}

func TestIfMatch(t *testing.T) {
	t.Parallel()
	const cur = `"abc"`
	cases := []struct {
		name    string
		header  string
		current string
		want    error
	}{
		{"match", cur, cur, nil},
		{"in list", `"x", "abc"`, cur, nil},
		{"star", "*", cur, nil},
		{"star on missing resource", "*", "", apperr.ErrPrecondition},
		{"mismatch", `"zzz"`, cur, apperr.ErrPrecondition},
		{"weak never matches", `W/"abc"`, cur, apperr.ErrPrecondition},
		{"missing header", "", cur, apperr.ErrPreconditionRequired},
		{"blank header", "  ", cur, apperr.ErrPreconditionRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := humakit.IfMatch(tc.header, tc.current)
			if tc.want == nil && err != nil {
				t.Fatalf("err = %v", err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want match for %v", err, tc.want)
			}
		})
	}
}

type putInput struct {
	humakit.IfMatchInput
}

type putOutput struct {
	ETag string `header:"ETag"`
}

func TestIfMatchThroughHuma(t *testing.T) {
	t.Parallel()
	current := humakit.ETag("v1")
	_, api := humatest.New(t, huma.DefaultConfig("test", "1.0.0"))
	huma.Register(api, huma.Operation{OperationID: "put", Method: http.MethodPut, Path: "/thing"},
		func(_ context.Context, in *putInput) (*putOutput, error) {
			if err := humakit.IfMatch(in.IfMatch, current); err != nil {
				return nil, humakit.Problem(err) //nolint:contextcheck // Problem has no context to pass.
			}
			return &putOutput{ETag: current}, nil
		})
	cases := []struct {
		name   string
		header string
		status int
	}{
		{"ok", current, 204},
		{"stale", `"old"`, 412},
		{"missing", "", 428},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var resp *httptest.ResponseRecorder
			if tc.header == "" {
				resp = api.Put("/thing")
			} else {
				resp = api.Put("/thing", "If-Match: "+tc.header)
			}
			if resp.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", resp.Code, tc.status, resp.Body)
			}
		})
	}
}
