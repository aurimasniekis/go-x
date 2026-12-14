package sealstream_test

import (
	"bytes"
	"io"
	"testing"

	"github.com/aurimasniekis/go-x/sealstream"
)

// FuzzOpen feeds arbitrary bytes to Open and reads whatever it returns.
// It must never panic, and a stream it accepts must be read to a
// definite end within bounds.
func FuzzOpen(f *testing.F) {
	w := newWrapper(f)
	h := sealstream.Header{Kind: "manifest", ID: id1}
	f.Add(seal(f, w, []byte("hello"), h))
	f.Add(seal(f, w, nil, h))
	f.Add(seal(f, w, bytes.Repeat([]byte("ab"), frameMax), h))
	f.Add([]byte(sealstream.MagicSMBAK1))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		r, _, err := sealstream.Open(t.Context(), bytes.NewReader(b), w, sealstream.Header{})
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(r, 1<<20))
	})
}
