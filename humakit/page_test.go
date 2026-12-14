package humakit_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/humakit"
)

func TestCursorRoundTrip(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, key, id string }{
		{"plain", "2026-01-01", "01J0"},
		{"empty key", "", "id"},
		{"unicode", "ž/ü?&=", "id with space"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := humakit.EncodeCursor(tc.key, tc.id)
			key, id, err := humakit.DecodeCursor(c)
			if err != nil || key != tc.key || id != tc.id {
				t.Fatalf("got (%q, %q, %v)", key, id, err)
			}
		})
	}
}

func TestDecodeCursorFirstPage(t *testing.T) {
	t.Parallel()
	key, id, err := humakit.DecodeCursor("")
	if key != "" || id != "" || err != nil {
		t.Errorf("got (%q, %q, %v)", key, id, err)
	}
}

func TestDecodeCursorRejects(t *testing.T) {
	t.Parallel()
	good := humakit.EncodeCursor("k", "id")
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	tampered := []byte(good)
	tampered[len(tampered)/2] ^= 1
	cases := []struct{ name, cursor string }{
		{"not base64", "%%%"},
		{"not json", enc("hello")},
		{"no id", enc(`{"k":"k","i":""}`)},
		{"non canonical", enc(`{"i":"id","k":"k"}`)},
		{"extra field", enc(`{"k":"k","i":"id","x":1}`)},
		{"padded", good + "="},
		{"tampered", string(tampered)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := humakit.DecodeCursor(tc.cursor); !isInvalid(err) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestPageParams(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		limit int
		want  int
	}{
		{"zero is default", 0, humakit.DefaultLimit},
		{"negative is default", -3, humakit.DefaultLimit},
		{"in range", 7, 7},
		{"capped", 5000, humakit.MaxLimit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := (humakit.PageParams{Limit: tc.limit}).Size(); got != tc.want {
				t.Errorf("Size() = %d, want %d", got, tc.want)
			}
		})
	}
	p := humakit.PageParams{Cursor: humakit.EncodeCursor("k", "i")}
	if k, i, err := p.After(); k != "k" || i != "i" || err != nil {
		t.Errorf("After() = (%q, %q, %v)", k, i, err)
	}
	if _, _, err := (humakit.PageParams{Cursor: "junk"}).After(); !isInvalid(err) {
		t.Errorf("After() err = %v", err)
	}
}

type row struct{ ID int }

func TestPaginate(t *testing.T) {
	t.Parallel()
	of := func(r row) (string, string) { return "k" + strconv.Itoa(r.ID), strconv.Itoa(r.ID) }
	rows := []row{{1}, {2}, {3}}
	cases := []struct {
		name     string
		rows     []row
		size     int
		wantLen  int
		wantNext string
	}{
		{"more rows", rows, 2, 2, humakit.EncodeCursor("k2", "2")},
		{"exact", rows, 3, 3, ""},
		{"fewer", rows[:1], 5, 1, ""},
		{"empty", nil, 5, 0, ""},
		{"bad size uses default", rows, 0, 3, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := humakit.Paginate(tc.rows, tc.size, of)
			if len(p.Items) != tc.wantLen || p.NextCursor != tc.wantNext {
				t.Fatalf("page = %+v", p)
			}
			b, _ := json.Marshal(p)
			if tc.wantLen == 0 && string(b) != `{"items":[]}` {
				t.Errorf("empty page JSON = %s", b)
			}
		})
	}
}

func isInvalid(err error) bool { return errors.Is(err, apperr.ErrInvalid) }
