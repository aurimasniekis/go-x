package objstore_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/objstore"
	"github.com/aurimasniekis/go-x/s3/s3test"
)

func sumOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func newLocal(t *testing.T) *objstore.Local {
	t.Helper()
	l, err := objstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

var bucketSeq atomic.Int64

// newS3 returns a store over a fresh bucket of srv and the bucket's name.
func newS3(t *testing.T, srv *s3test.Server, opts ...objstore.S3Option) (*objstore.S3, string) {
	t.Helper()
	bucket := fmt.Sprintf("bucket-%d", bucketSeq.Add(1))
	return objstore.NewS3(srv.Client(t, bucket, true), opts...), bucket
}

func mustPut(t *testing.T, s objstore.Store, key string, data []byte) {
	t.Helper()
	if err := s.Put(t.Context(), key, bytes.NewReader(data), int64(len(data)), sumOf(data)); err != nil {
		t.Fatalf("Put(%q): %v", key, err)
	}
}

func mustRead(t *testing.T, s objstore.Store, key string) []byte {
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

func keysOf(t *testing.T, l objstore.Lister, prefix string) []string {
	t.Helper()
	var keys []string
	for info, err := range l.List(t.Context(), prefix) {
		if err != nil {
			t.Fatalf("List(%q): %v", prefix, err)
		}
		keys = append(keys, info.Key)
	}
	return keys
}

func withCancel(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithCancel(t.Context())
}

var errBoom = errors.New("boom")

// failingStore refuses every Put.
type failingStore struct{ objstore.Store }

func (failingStore) Put(context.Context, string, io.Reader, int64, string) error { return errBoom }

// statFails fails Stat with an error that is not ErrNotFound.
type statFails struct{ objstore.Store }

func (statFails) Stat(context.Context, string) (objstore.Info, error) {
	return objstore.Info{}, errBoom
}

// deleteFails fails Delete but keeps listing.
type deleteFails struct{ *objstore.Local }

func (deleteFails) Delete(context.Context, string) error { return errBoom }

// countingStore counts the puts that reach the wrapped store.
type countingStore struct {
	objstore.Store
	puts atomic.Int64
}

func (c *countingStore) Put(ctx context.Context, key string, r io.Reader, size int64, sum string) error {
	c.puts.Add(1)
	return c.Store.Put(ctx, key, r, size, sum)
}

func (c *countingStore) List(ctx context.Context, prefix string) iter.Seq2[objstore.Info, error] {
	l, _ := c.Store.(objstore.Lister)
	return l.List(ctx, prefix)
}

// backend is a store plus a way to make one of its objects look old.
type backend struct {
	name string
	new  func(t *testing.T) (objstore.Store, func(key string, mod time.Time))
}

func backends() []backend {
	return []backend{
		{"local", func(t *testing.T) (objstore.Store, func(string, time.Time)) {
			t.Helper()
			dir := t.TempDir()
			l, err := objstore.NewLocal(dir)
			if err != nil {
				t.Fatal(err)
			}
			return l, func(key string, mod time.Time) {
				t.Helper()
				if err := os.Chtimes(filepath.Join(dir, filepath.FromSlash(key)), mod, mod); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"s3", func(t *testing.T) (objstore.Store, func(string, time.Time)) {
			t.Helper()
			srv := s3test.New(t, "AKIATEST")
			s, bucket := newS3(t, srv)
			return s, func(key string, mod time.Time) { srv.SetModTime(bucket, key, mod) }
		}},
	}
}
