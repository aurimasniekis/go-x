package humakit_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/humakit"
)

// TestETagFormatStable pins the documented tag format: clients re-implement it.
func TestETagFormatStable(t *testing.T) {
	t.Parallel()
	for v, want := range map[any]string{
		int64(3): `"4e07408562bedb8b60ce05c1decfe3ad"`,
		"abc":    `"6cc43f858fbb763301637b5af970e2a4"`,
	} {
		if got := humakit.ETag(v); got != want {
			t.Errorf("ETag(%#v) = %s, want %s", v, got, want)
		}
	}
}

func TestTagItems(t *testing.T) {
	t.Parallel()
	type item struct {
		humakit.ETagField
		ID      string `json:"id"`
		Version int64  `json:"version"`
	}
	items := []item{{ID: "a", Version: 3}, {ID: "b", Version: 4}}
	got := humakit.TagItems(items, func(i item) any { return i.Version })
	if got[0].ETag != humakit.ETag(int64(3)) || got[1].ETag != humakit.ETag(int64(4)) || items[0].ETag != got[0].ETag {
		t.Errorf("tags = %q, %q", got[0].ETag, got[1].ETag)
	}
	if err := humakit.IfMatch(got[0].ETag, humakit.ETag(int64(3))); err != nil {
		t.Errorf("echoed tag rejected: %v", err)
	}
}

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
		{"weakened", `W/"abc"`, cur, nil},
		{"weakened in list", `"x", W/"abc"`, cur, nil},
		{"weakened stale", `W/"old"`, cur, apperr.ErrPrecondition},
		{"lowercase weak prefix", `w/"abc"`, cur, apperr.ErrPrecondition},
		{"weak star", "W/*", cur, apperr.ErrPrecondition},
		{"weak unquoted", "W/abc", "abc", apperr.ErrPrecondition},
		{"two weak prefixes", `W/W/"abc"`, cur, apperr.ErrPrecondition},
		{"weak current, same tag", `W/"abc"`, `W/"abc"`, apperr.ErrPrecondition},
		{"weak current, strong tag", cur, `W/"abc"`, apperr.ErrPrecondition},
		{"weak current, doubled prefix", `W/W/"abc"`, `W/"abc"`, apperr.ErrPrecondition},
		{"weak current, star", "*", `W/"abc"`, nil},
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

func TestIfMatchCodingSuffix(t *testing.T) {
	t.Parallel()
	current := humakit.ETag("v2")
	hash := strings.Trim(current, `"`)
	stale := strings.Trim(humakit.ETag("v1"), `"`)
	quoted := func(s string) string { return `"` + s + `"` }
	cases := []struct {
		name    string
		header  string
		current string
		ok      bool
	}{
		{"unknown suffix", quoted(hash + "-lz4"), current, false},
		{"two suffixes", quoted(hash + "-gzip-br"), current, false},
		{"same suffix twice", quoted(hash + "-gzip-gzip"), current, false},
		{"suffix outside quotes", current + "-gzip", current, false},
		{"unquoted", hash + "-gzip", current, false},
		{"uppercase hex", quoted(strings.ToUpper(hash) + "-gzip"), quoted(strings.ToUpper(hash)), false},
		{"31 digits", quoted(hash[:31] + "-gzip"), quoted(hash[:31]), false},
		{"33 digits", quoted(hash + "0-gzip"), quoted(hash + "0"), false},
		{"not hex", quoted(hash[:31] + "g-gzip"), quoted(hash[:31] + "g"), false},
		{"other format", `"v1-gzip"`, `"v1"`, false},
		{"other format, exact", `"v1-gzip"`, `"v1-gzip"`, true},
		{"suffixed current, exact", quoted(hash + "-gzip"), quoted(hash + "-gzip"), true},
		{"weak current", quoted(hash + "-gzip"), "W/" + current, false},
	}
	for _, coding := range []string{"gzip", "br", "zstd", "deflate"} {
		suffixed := quoted(hash + "-" + coding)
		add := func(name, header string, ok bool) {
			cases = append(cases, struct {
				name    string
				header  string
				current string
				ok      bool
			}{coding + " " + name, header, current, ok})
		}
		add("alone", suffixed, true)
		add("weak", "W/"+suffixed, true)
		add("in list", `"x", `+suffixed, true)
		add("weak in list", `"x", W/`+suffixed, true)
		add("stale", quoted(stale+"-"+coding), false)
		add("stale weak", "W/"+quoted(stale+"-"+coding), false)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := humakit.IfMatch(tc.header, tc.current)
			if tc.ok && err != nil {
				t.Fatalf("IfMatch(%s, %s) = %v", tc.header, tc.current, err)
			}
			if !tc.ok && !errors.Is(err, apperr.ErrPrecondition) {
				t.Fatalf("IfMatch(%s, %s) = %v, want precondition failed", tc.header, tc.current, err)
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
		{"weakened by a proxy", "W/" + current, 204},
		{"suffixed by a proxy", strings.TrimSuffix(current, `"`) + `-gzip"`, 204},
		{"stale", `"old"`, 412},
		{"weakened stale", `W/"old"`, 412},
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
