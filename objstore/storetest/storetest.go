package storetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/objstore"
)

// Run runs the conformance suite against stores built by newStore. newStore is
// called once per case, with that case's *testing.T, and must return a new
// empty store each time; it may register cleanups on t. Cases run in
// parallel.
func Run(t *testing.T, newStore func(t *testing.T) objstore.Store) {
	t.Helper()
	cases := []struct {
		name string
		fn   func(t *testing.T, s objstore.Store)
	}{
		{"put and open", putOpen},
		{"empty object", emptyObject},
		{"large object", largeObject},
		{"seek", seek},
		{"stat", stat},
		{"missing", missing},
		{"replace", replace},
		{"delete", deleteCase},
		{"checksum mismatch", checksumMismatch},
		{"checksum mismatch keeps old", checksumKeepsOld},
		{"unverified put", unverifiedPut},
		{"malformed checksum", malformedChecksum},
		{"short reader", shortReader},
		{"invalid keys", invalidKeys},
		{"awkward keys", awkwardKeys},
		{"canceled context", canceled},
		{"concurrent", concurrent},
		{"list", list},
		{"rename", rename},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.fn(t, newStore(t))
		})
	}
}

var errDiffer = errors.New("read back different content")

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func put(t *testing.T, s objstore.Store, key string, data []byte) {
	t.Helper()
	if err := s.Put(t.Context(), key, bytes.NewReader(data), int64(len(data)), sum(data)); err != nil {
		t.Fatalf("Put(%q): %v", key, err)
	}
}

func readAll(t *testing.T, s objstore.Store, key string) []byte {
	t.Helper()
	o, err := s.Open(t.Context(), key)
	if err != nil {
		t.Fatalf("Open(%q): %v", key, err)
	}
	defer func() { _ = o.Close() }()
	b, err := io.ReadAll(o)
	if err != nil {
		t.Fatalf("read %q: %v", key, err)
	}
	return b
}

func absent(t *testing.T, s objstore.Store, key string) {
	t.Helper()
	if _, err := s.Stat(t.Context(), key); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("Stat(%q) after a failed put: %v, want ErrNotFound", key, err)
	}
}

func putOpen(t *testing.T, s objstore.Store) {
	t.Helper()
	data := []byte("hello, object store")
	put(t, s, "docs/hello.txt", data)
	if got := readAll(t, s, "docs/hello.txt"); !bytes.Equal(got, data) {
		t.Fatalf("read %q, want %q", got, data)
	}
	o, err := s.Open(t.Context(), "docs/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.Close() }()
	if info := o.Info(); info.Key != "docs/hello.txt" || info.Size != int64(len(data)) {
		t.Fatalf("Info() = %+v", info)
	}
}

func emptyObject(t *testing.T, s objstore.Store) {
	t.Helper()
	put(t, s, "empty", nil)
	if got := readAll(t, s, "empty"); len(got) != 0 {
		t.Fatalf("read %d bytes of an empty object", len(got))
	}
	info, err := s.Stat(t.Context(), "empty")
	if err != nil || info.Size != 0 {
		t.Fatalf("Stat = %+v, %v", info, err)
	}
}

func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31 + i>>8)
	}
	return b
}

func largeObject(t *testing.T, s objstore.Store) {
	t.Helper()
	data := pattern(1<<20 + 123)
	put(t, s, "big/blob.bin", data)
	if got := readAll(t, s, "big/blob.bin"); !bytes.Equal(got, data) {
		t.Fatalf("a %d byte object read back different (%d bytes)", len(data), len(got))
	}
}

func seek(t *testing.T, s objstore.Store) {
	t.Helper()
	data := pattern(5000)
	put(t, s, "seek", data)
	o, err := s.Open(t.Context(), "seek")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.Close() }()
	steps := []struct {
		name   string
		off    int64
		whence int
		want   int64
		read   int
	}{
		{"start", 100, io.SeekStart, 100, 50},
		{"current", 25, io.SeekCurrent, 175, 50},
		{"end", -10, io.SeekEnd, 4990, 10},
		{"back to zero", 0, io.SeekStart, 0, 300},
		{"to the end", 0, io.SeekEnd, 5000, 0},
	}
	for _, st := range steps {
		pos, err := o.Seek(st.off, st.whence)
		if err != nil || pos != st.want {
			t.Fatalf("%s: Seek = %d, %v, want %d", st.name, pos, err, st.want)
		}
		buf := make([]byte, st.read)
		n, err := io.ReadFull(o, buf)
		if st.read == 0 {
			if n != 0 {
				t.Fatalf("%s: read %d bytes at the end", st.name, n)
			}
			continue
		}
		if err != nil || !bytes.Equal(buf, data[st.want:st.want+int64(st.read)]) {
			t.Fatalf("%s: read %d bytes, %v: content differs", st.name, n, err)
		}
	}
	if _, err := o.Seek(-1, io.SeekStart); err == nil {
		t.Fatal("Seek to a negative position succeeded")
	}
	rest, err := io.ReadAll(o)
	if err != nil {
		t.Fatalf("read after a failed seek: %v", err)
	}
	if len(rest) != 0 {
		t.Fatalf("read %d bytes past the end after a failed seek", len(rest))
	}
}

func stat(t *testing.T, s objstore.Store) {
	t.Helper()
	put(t, s, "a/b", []byte("12345"))
	info, err := s.Stat(t.Context(), "a/b")
	if err != nil {
		t.Fatal(err)
	}
	if info.Key != "a/b" || info.Size != 5 {
		t.Fatalf("Stat = %+v", info)
	}
	if _, offset := info.ModTime.Zone(); info.ModTime.IsZero() || offset != 0 {
		t.Fatalf("ModTime = %v, want a UTC time", info.ModTime)
	}
}

func missing(t *testing.T, s objstore.Store) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.Open(ctx, "nope/x"); !errors.Is(err, objstore.ErrNotFound) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Open missing: %v, want ErrNotFound and fs.ErrNotExist", err)
	}
	if _, err := s.Stat(ctx, "nope/x"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("Stat missing: %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, "nope/x"); err != nil {
		t.Fatalf("Delete missing: %v", err)
	}
	// Below an object, and a folder that holds objects, are not objects.
	put(t, s, "dir/file", []byte("x"))
	if _, err := s.Stat(ctx, "dir"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("Stat of a folder: %v, want ErrNotFound", err)
	}
	if _, err := s.Stat(ctx, "dir/file/below"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("Stat below an object: %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, "dir"); err != nil {
		t.Fatalf("Delete of a folder: %v", err)
	}
	if got := readAll(t, s, "dir/file"); string(got) != "x" {
		t.Fatalf("Delete of a folder damaged its content: %q", got)
	}
}

func replace(t *testing.T, s objstore.Store) {
	t.Helper()
	put(t, s, "k", []byte("first version"))
	put(t, s, "k", []byte("second"))
	if got := readAll(t, s, "k"); string(got) != "second" {
		t.Fatalf("read %q after a replace", got)
	}
}

func deleteCase(t *testing.T, s objstore.Store) {
	t.Helper()
	put(t, s, "x/y/z", []byte("data"))
	put(t, s, "x/y/w", []byte("data"))
	if err := s.Delete(t.Context(), "x/y/z"); err != nil {
		t.Fatal(err)
	}
	absent(t, s, "x/y/z")
	if got := readAll(t, s, "x/y/w"); string(got) != "data" {
		t.Fatalf("a sibling changed: %q", got)
	}
	if err := s.Delete(t.Context(), "x/y/z"); err != nil {
		t.Fatalf("second Delete: %v", err)
	}
}

func checksumMismatch(t *testing.T, s objstore.Store) {
	t.Helper()
	data := []byte("the real content")
	err := s.Put(t.Context(), "bad/object", bytes.NewReader(data), int64(len(data)), sum([]byte("something else")))
	if !errors.Is(err, objstore.ErrChecksum) {
		t.Fatalf("Put with a wrong sha256: %v, want ErrChecksum", err)
	}
	absent(t, s, "bad/object")
}

func checksumKeepsOld(t *testing.T, s objstore.Store) {
	t.Helper()
	put(t, s, "k", []byte("old"))
	err := s.Put(t.Context(), "k", strings.NewReader("new"), 3, sum([]byte("other")))
	if !errors.Is(err, objstore.ErrChecksum) {
		t.Fatalf("Put with a wrong sha256: %v, want ErrChecksum", err)
	}
	if got := readAll(t, s, "k"); string(got) != "old" {
		t.Fatalf("a failed put changed the object to %q", got)
	}
}

func unverifiedPut(t *testing.T, s objstore.Store) {
	t.Helper()
	if err := s.Put(t.Context(), "free", strings.NewReader("no sum"), 6, ""); err != nil {
		t.Fatalf("Put without a sha256: %v", err)
	}
	if got := readAll(t, s, "free"); string(got) != "no sum" {
		t.Fatalf("read %q", got)
	}
}

func malformedChecksum(t *testing.T, s objstore.Store) {
	t.Helper()
	for _, bad := range []string{"abc", strings.Repeat("g", 64), strings.ToUpper(sum([]byte("x")))} {
		err := s.Put(t.Context(), "m", strings.NewReader("x"), 1, bad)
		if !errors.Is(err, objstore.ErrChecksum) {
			t.Errorf("Put with sha256 %q: %v, want ErrChecksum", bad, err)
		}
	}
	absent(t, s, "m")
}

func shortReader(t *testing.T, s objstore.Store) {
	t.Helper()
	err := s.Put(t.Context(), "short", strings.NewReader("12345"), 10, "")
	if !errors.Is(err, objstore.ErrSize) {
		t.Fatalf("Put of 5 bytes declared as 10: %v, want ErrSize", err)
	}
	absent(t, s, "short")
}

func invalidKeys(t *testing.T, s objstore.Store) {
	t.Helper()
	ctx := t.Context()
	keys := []string{
		"", "/lead", "trail/", "a//b", "a/./b", "a/../b", "..", ".", "bad\x00nul",
		"bad\xffutf8", strings.Repeat("k", 1025),
	}
	for _, k := range keys {
		name := fmt.Sprintf("%.20q", k)
		if err := s.Put(ctx, k, strings.NewReader("x"), 1, ""); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Put(%s): %v, want ErrInvalidKey", name, err)
		}
		if _, err := s.Open(ctx, k); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Open(%s): %v, want ErrInvalidKey", name, err)
		}
		if _, err := s.Stat(ctx, k); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Stat(%s): %v, want ErrInvalidKey", name, err)
		}
		if err := s.Delete(ctx, k); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Delete(%s): %v, want ErrInvalidKey", name, err)
		}
	}
}

func awkwardKeys(t *testing.T, s objstore.Store) {
	t.Helper()
	for i, k := range []string{"with space/a b.txt", "ünï/çödé", "plus+and=eq&x/x?y#z", "100%/done", "UPPER/Case", "dot.in/side.name."} {
		data := []byte(fmt.Sprintf("content %d", i))
		put(t, s, k, data)
		if got := readAll(t, s, k); !bytes.Equal(got, data) {
			t.Errorf("key %q read back %q", k, got)
		}
	}
}

func canceled(t *testing.T, s objstore.Store) {
	t.Helper()
	put(t, s, "present", []byte("x"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Put(ctx, "later", strings.NewReader("x"), 1, ""); err == nil {
		t.Error("Put with a canceled context succeeded")
	}
	if _, err := s.Stat(ctx, "present"); err == nil {
		t.Error("Stat with a canceled context succeeded")
	}
	if _, err := s.Open(ctx, "present"); err == nil {
		t.Error("Open with a canceled context succeeded")
	}
	absent(t, s, "later")
}

func concurrent(t *testing.T, s objstore.Store) {
	t.Helper()
	const n = 8
	errs := make(chan error, n)
	for i := range n {
		go func() {
			key := fmt.Sprintf("c/%d", i)
			data := pattern(1000 + i)
			if err := s.Put(t.Context(), key, bytes.NewReader(data), int64(len(data)), sum(data)); err != nil {
				errs <- err
				return
			}
			o, err := s.Open(t.Context(), key)
			if err != nil {
				errs <- err
				return
			}
			defer func() { _ = o.Close() }()
			got, err := io.ReadAll(o)
			if err == nil && !bytes.Equal(got, data) {
				err = fmt.Errorf("%w: %s", errDiffer, key)
			}
			errs <- err
		}()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func list(t *testing.T, s objstore.Store) {
	t.Helper()
	l, ok := s.(objstore.Lister)
	if !ok {
		t.Skip("the store does not implement objstore.Lister")
	}
	keys := []string{"a/b", "a.b", "a/c/d", "a0", "b/x", "ünï/1", "z"}
	for _, k := range keys {
		put(t, s, k, []byte(k))
	}
	collect := func(prefix string) []string {
		t.Helper()
		var got []string
		for info, err := range l.List(t.Context(), prefix) {
			if err != nil {
				t.Fatalf("List(%q): %v", prefix, err)
			}
			if info.Size != int64(len(info.Key)) || info.ModTime.IsZero() {
				t.Errorf("List(%q) yielded %+v", prefix, info)
			}
			got = append(got, info.Key)
		}
		return got
	}
	want := slices.Clone(keys)
	slices.Sort(want)
	if got := collect(""); !slices.Equal(got, want) {
		t.Errorf("List(\"\") = %q, want %q", got, want)
	}
	for prefix, want := range map[string][]string{
		"a/":    {"a/b", "a/c/d"},
		"a":     {"a.b", "a/b", "a/c/d", "a0"},
		"a/c":   {"a/c/d"},
		"b/x":   {"b/x"},
		"nope/": nil,
		"zz":    nil,
	} {
		if got := collect(prefix); !slices.Equal(got, want) {
			t.Errorf("List(%q) = %q, want %q", prefix, got, want)
		}
	}
	n := 0
	for _, err := range l.List(t.Context(), "") {
		if err != nil {
			t.Fatal(err)
		}
		if n++; n == 2 {
			break
		}
	}
	for _, err := range l.List(t.Context(), "a/../b") {
		if !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("List with a .. segment: %v, want ErrInvalidKey", err)
		}
	}
}

func rename(t *testing.T, s objstore.Store) {
	t.Helper()
	r, ok := s.(objstore.Renamer)
	if !ok {
		t.Skip("the store does not implement objstore.Renamer")
	}
	ctx := t.Context()
	put(t, s, "from/one", []byte("one"))
	put(t, s, "to/two", []byte("two"))
	if err := r.Rename(ctx, "from/one", "to/new/one"); err != nil {
		t.Fatal(err)
	}
	absent(t, s, "from/one")
	if got := readAll(t, s, "to/new/one"); string(got) != "one" {
		t.Fatalf("renamed content %q", got)
	}
	if err := r.Rename(ctx, "to/new/one", "to/two"); err != nil {
		t.Fatalf("Rename over an existing object: %v", err)
	}
	if got := readAll(t, s, "to/two"); string(got) != "one" {
		t.Fatalf("replaced content %q", got)
	}
	if err := r.Rename(ctx, "to/two", "to/two"); err != nil {
		t.Fatalf("Rename onto itself: %v", err)
	}
	if err := r.Rename(ctx, "missing", "other"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("Rename of a missing key: %v, want ErrNotFound", err)
	}
	if err := r.Rename(ctx, "../x", "y"); !errors.Is(err, objstore.ErrInvalidKey) {
		t.Fatalf("Rename from an invalid key: %v, want ErrInvalidKey", err)
	}
	if err := r.Rename(ctx, "to/two", ""); !errors.Is(err, objstore.ErrInvalidKey) {
		t.Fatalf("Rename to an invalid key: %v, want ErrInvalidKey", err)
	}
}
