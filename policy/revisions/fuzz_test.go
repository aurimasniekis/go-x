package revisions_test

import (
	"bytes"
	"errors"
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
