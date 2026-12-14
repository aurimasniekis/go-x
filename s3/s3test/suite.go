package s3test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/s3"
)

// Run runs the conformance suite against the client newClient returns for
// each subtest: put with and without a content hash, whole and ranged get,
// stat, delete, missing objects, and listing of keys and prefixes. The
// client must point at an empty bucket that the suite may fill with keys
// under "suite/"; the suite does not clean up. It is meant for [New]
// servers, in either addressing style, and for checking a real provider
// by hand.
func Run(t *testing.T, newClient func(t *testing.T) *s3.Client) {
	t.Helper()
	data := []byte("0123456789abcdefghij")
	sum := sha256.Sum256(data)

	t.Run("put and get", func(t *testing.T) {
		t.Parallel()
		c := newClient(t)
		ctx := t.Context()
		for name, hash := range map[string][]byte{"hashed": sum[:], "unhashed": nil} {
			key := "suite/put-" + name
			if err := c.Put(ctx, key, bytes.NewReader(data), int64(len(data)), hash); err != nil {
				t.Fatalf("Put %s: %v", name, err)
			}
			body, n, err := c.Get(ctx, key)
			if err != nil {
				t.Fatalf("Get %s: %v", name, err)
			}
			got, _ := io.ReadAll(body)
			_ = body.Close()
			if !bytes.Equal(got, data) || n != int64(len(data)) {
				t.Errorf("Get %s = %q (%d bytes), want %q", name, got, n, data)
			}
		}
	})

	t.Run("range", func(t *testing.T) {
		t.Parallel()
		c := newClient(t)
		ctx := t.Context()
		const key = "suite/range"
		if err := c.Put(ctx, key, bytes.NewReader(data), int64(len(data)), sum[:]); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			off, n int64
			want   string
		}{{0, 4, "0123"}, {10, 5, "abcde"}, {15, -1, "fghij"}, {15, 100, "fghij"}} {
			body, n, err := c.GetRange(ctx, key, tc.off, tc.n)
			if err != nil {
				t.Fatalf("GetRange(%d, %d): %v", tc.off, tc.n, err)
			}
			got, _ := io.ReadAll(body)
			_ = body.Close()
			if string(got) != tc.want || n != int64(len(tc.want)) {
				t.Errorf("GetRange(%d, %d) = %q (%d), want %q", tc.off, tc.n, got, n, tc.want)
			}
		}
	})

	t.Run("stat delete missing", func(t *testing.T) {
		t.Parallel()
		c := newClient(t)
		ctx := t.Context()
		const key = "suite/stat"
		if err := c.Put(ctx, key, bytes.NewReader(data), int64(len(data)), nil); err != nil {
			t.Fatal(err)
		}
		o, err := c.Stat(ctx, key)
		if err != nil || o.Key != key || o.Size != int64(len(data)) || o.LastModified.IsZero() {
			t.Fatalf("Stat = %+v, %v", o, err)
		}
		if err := c.Delete(ctx, key); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if _, err := c.Stat(ctx, key); !errors.Is(err, s3.ErrNotFound) {
			t.Errorf("Stat after delete = %v, want ErrNotFound", err)
		}
		if _, _, err := c.Get(ctx, key); !errors.Is(err, s3.ErrNotFound) {
			t.Errorf("Get after delete = %v, want ErrNotFound", err)
		}
		if err := c.Delete(ctx, key); err != nil {
			t.Errorf("Delete of a missing object = %v, want nil", err)
		}
	})

	t.Run("list", func(t *testing.T) {
		t.Parallel()
		c := newClient(t)
		ctx := t.Context()
		for _, k := range []string{"suite/list/a/1", "suite/list/a/2", "suite/list/b/1", "suite/list/c"} {
			if err := c.Put(ctx, k, bytes.NewReader(data), int64(len(data)), nil); err != nil {
				t.Fatal(err)
			}
		}
		var keys []string
		for o, err := range c.List(ctx, "suite/list/") {
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			keys = append(keys, o.Key)
		}
		if want := []string{"suite/list/a/1", "suite/list/a/2", "suite/list/b/1", "suite/list/c"}; !slices.Equal(keys, want) {
			t.Errorf("List = %v, want %v", keys, want)
		}
		var prefixes []string
		for p, err := range c.ListPrefixes(ctx, "suite/list/") {
			if err != nil {
				t.Fatalf("ListPrefixes: %v", err)
			}
			prefixes = append(prefixes, p)
		}
		if want := []string{"suite/list/a/", "suite/list/b/"}; !slices.Equal(prefixes, want) {
			t.Errorf("ListPrefixes = %v, want %v", prefixes, want)
		}
	})
}
