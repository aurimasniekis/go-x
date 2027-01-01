package revisions_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/policy/revisions"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// Whatever Append accepts is read back unchanged; the rest is refused.
func FuzzAppendGet(f *testing.F) {
	s, _ := newStore(f, sqlitetest.TxMax(0))
	f.Add("a", []byte("v1"), "alice", "note")
	f.Add("mail/welcome:en", []byte{0, 255}, "", "\x00")
	f.Add("a b", []byte{}, "\xff", "")
	f.Fuzz(func(t *testing.T, name string, content []byte, author, note string) {
		latest, err := s.Latest(t.Context(), name)
		if err != nil {
			if !errors.Is(err, revisions.ErrInvalidOption) {
				t.Fatal(err)
			}
			return
		}
		r, err := s.Append(t.Context(), revisions.Draft{Name: name, Content: content, Author: author, Note: note}, latest)
		if err != nil {
			if !errors.Is(err, revisions.ErrInvalidOption) && !errors.Is(err, revisions.ErrTooLarge) {
				t.Fatal(err)
			}
			return
		}
		got, err := s.Get(t.Context(), name, r.Number)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got.Content, content) || got.Author != author || got.Note != note || got.Digest != r.Digest {
			t.Fatalf("got %+v", got)
		}
	})
}

// No request makes the handler fail or store a report for another follower.
func FuzzHandler(f *testing.F) {
	s, _, _ := newFollowed(f)
	publish(f, s, "rules", "v1")
	h := revisions.Handler(s, func(*http.Request) (string, error) { return "a", nil }, revisions.WithMaxWait(0))
	f.Add("GET", "name=rules&sequence=1&wait=1s", "")
	f.Add("POST", "name=rules", `{"sequence":0,"pending":0,"max_age_ms":1}`)
	f.Add("POST", "name=rules", `{"id":"b","max_age_ms":1}`)
	f.Fuzz(func(t *testing.T, method, rawQuery, body string) {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", strings.NewReader(body))
		r.Method, r.URL.RawQuery = method, rawQuery
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		// The limit of names is the one refusal that depends on earlier input.
		if w.Code >= 500 {
			t.Fatalf("%q %q %q: %d", method, rawQuery, body, w.Code)
		}
		c, err := s.Converged(t.Context(), "rules", 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, fs := range [][]revisions.Follower{c.Applied, c.Behind, c.Silent} {
			for _, got := range fs {
				if got.ID != "a" {
					t.Fatalf("stored for %q", got.ID)
				}
			}
		}
	})
}

// The client hands over only a document that matches its digest and is not
// older than what is held.
func FuzzClientLoad(f *testing.F) {
	const hello = "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	have := revisions.Head{Name: "rules", Number: 1, Sequence: 3, Digest: hello}
	f.Add(200, `{"name":"rules","number":1,"sequence":4,"digest":"`+hello+`","content":"aGVsbG8="}`)
	f.Add(204, "")
	f.Add(404, `{"error":"not_active"}`)
	f.Fuzz(func(t *testing.T, status int, body string) {
		c, err := revisions.NewClient("http://example.com", &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		r, h, err := c.Loader("rules")(t.Context(), have)
		if err != nil {
			return
		}
		if h.Sequence <= have.Sequence || h.Digest != r.Digest || h.Name != "rules" {
			t.Fatalf("took %+v %+v", r, h)
		}
	})
}
