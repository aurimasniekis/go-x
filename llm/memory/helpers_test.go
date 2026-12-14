package memory_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory"
)

func hexSum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

type contextT = context.Context

func newStore(tb testing.TB, opts ...memory.Option) *memory.Store {
	tb.Helper()
	m := memory.NewMemory()
	st, err := memory.New(m, m, opts...)
	if err != nil {
		tb.Fatal(err)
	}
	return st
}

var demo = memory.MustParseScope("project/demo")

func put(p, data string) memory.Change {
	return memory.Change{Op: memory.OpPut, Path: p, Data: []byte(data)}
}

func del(p string) memory.Change { return memory.Change{Op: memory.OpDelete, Path: p} }

func commit(tb testing.TB, st *memory.Store, base string, ch ...memory.Change) *memory.Result {
	tb.Helper()
	r, err := st.Commit(tb.Context(), demo, base, ch, memory.Meta{Session: "ses-b", Key: ""})
	if err != nil {
		tb.Fatalf("Commit: %v", err)
	}
	return r
}

func files(tb testing.TB, st *memory.Store) map[string]string {
	tb.Helper()
	c := st.Collection(demo)
	snap, err := c.Snapshot(tb.Context(), "")
	if err != nil {
		tb.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range snap.Files {
		d, err := c.ReadFile(tb.Context(), "", f.Path)
		if err != nil {
			tb.Fatal(err)
		}
		out[f.Path] = string(d)
	}
	return out
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestChangeBaseInvalid(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	if _, err := st.Commit(t.Context(), demo, "", []memory.Change{{Op: memory.OpPut, Path: "b.md", Base: "zz"}}, memory.Meta{}); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("bad change base: %v", err)
	}
}
