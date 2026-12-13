package apperr_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
)

// FuzzProblemJSON checks that any JSON object decodes without panicking,
// and that a decoded problem encodes and decodes back to itself.
func FuzzProblemJSON(f *testing.F) {
	for _, seed := range []string{
		`{}`,
		`null`,
		`{"type":"about:blank","title":"Not Found","status":404,"detail":"x","code":"not_found"}`,
		`{"errors":[{"field":"a","message":"b"}],"x":{"y":[1,2,null]}}`,
		`{"status":"404","errors":"no","big":1e400}`,
		`{"status":4.5,"code":["x"],"":0}`,
		`{"errors":[{"field":1}]}`,
		`[]`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var p apperr.Problem
		if err := json.Unmarshal(data, &p); err != nil {
			return
		}
		out, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("Marshal(%#v): %v", p, err)
		}
		var back apperr.Problem
		if err := json.Unmarshal(out, &back); err != nil {
			t.Fatalf("Unmarshal(%s): %v", out, err)
		}
		if !reflect.DeepEqual(p, back) {
			t.Fatalf("round trip changed the problem\n in: %s\nout: %s\n%#v\n%#v", data, out, p, back)
		}
		_ = p.Err()
		if _, err := json.Marshal(p.Envelope()); err != nil {
			t.Fatalf("Marshal(Envelope): %v", err)
		}
	})
}

// FuzzCodeForStatus checks that every status maps to a code that is empty
// exactly for non-error statuses and contains only snake-case characters.
func FuzzCodeForStatus(f *testing.F) {
	for _, s := range []int{0, 200, 400, 404, 418, 451, 499, 500, 599, 600, -1} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, status int) {
		c := apperr.CodeForStatus(status)
		if (c == "") != (status < 400) {
			t.Fatalf("CodeForStatus(%d) = %q", status, c)
		}
		for _, r := range c {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
				t.Fatalf("CodeForStatus(%d) = %q has %q", status, c, r)
			}
		}
	})
}
