package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/objstore"
	"github.com/aurimasniekis/go-x/objstore/storetest"
	"github.com/aurimasniekis/go-x/s3/s3test"
)

func TestS3Conformance(t *testing.T) {
	t.Parallel()
	srv := s3test.New(t, "AKIATEST")
	t.Run("plain", func(t *testing.T) {
		t.Parallel()
		storetest.Run(t, func(t *testing.T) objstore.Store {
			t.Helper()
			s, _ := newS3(t, srv)
			return s
		})
	})
	t.Run("key prefix", func(t *testing.T) {
		t.Parallel()
		storetest.Run(t, func(t *testing.T) objstore.Store {
			t.Helper()
			s, _ := newS3(t, srv, objstore.WithKeyPrefix("/tenant/blobs"))
			return s
		})
	})
}

func TestS3ChecksumLeavesNothing(t *testing.T) {
	t.Parallel()
	srv := s3test.New(t, "AKIATEST")
	s, bucket := newS3(t, srv)
	err := s.Put(t.Context(), "k", strings.NewReader("data"), 4, sumOf([]byte("not data")))
	if !errors.Is(err, objstore.ErrChecksum) {
		t.Fatalf("Put = %v, want ErrChecksum", err)
	}
	if keys := srv.Keys(bucket); len(keys) != 0 {
		t.Fatalf("objects left in the bucket: %v", keys)
	}
}

func TestS3KeyPrefix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, prefix, wantKey string
	}{
		{"slash added", "a/b", "a/b/k"},
		{"leading slash dropped", "/a/", "a/k"},
		{"none", "", "k"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := s3test.New(t, "AKIATEST")
			s, bucket := newS3(t, srv, objstore.WithKeyPrefix(tt.prefix))
			mustPut(t, s, "k", []byte("v"))
			if keys := srv.Keys(bucket); len(keys) != 1 || keys[0] != tt.wantKey {
				t.Fatalf("bucket keys = %v, want [%s]", keys, tt.wantKey)
			}
			if got := keysOf(t, s, ""); len(got) != 1 || got[0] != "k" {
				t.Fatalf("List = %v, want [k]", got)
			}
		})
	}
}

func TestS3SeekUsesRanges(t *testing.T) {
	t.Parallel()
	srv := s3test.New(t, "AKIATEST")
	s, _ := newS3(t, srv)
	data := bytes.Repeat([]byte("0123456789"), 100)
	mustPut(t, s, "k", data)
	o, err := s.Open(t.Context(), "k")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.Close() }()
	before := srv.Ranges()
	if _, err := o.Seek(990, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(o)
	if err != nil || !bytes.Equal(got, data[990:]) {
		t.Fatalf("read %q, %v", got, err)
	}
	if srv.Ranges() != before+1 {
		t.Fatalf("ranged requests = %d, want %d", srv.Ranges(), before+1)
	}
	if _, err := o.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(o, make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Seek(0, 99); err == nil {
		t.Fatal("Seek with an invalid whence succeeded")
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	if err := o.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestS3ServerErrors(t *testing.T) {
	t.Parallel()
	srv := s3test.New(t, "AKIATEST")
	s, _ := newS3(t, srv)
	mustPut(t, s, "k", []byte("data"))
	srv.Fail(func(r *http.Request) int {
		if r.Method == http.MethodGet {
			return http.StatusInternalServerError
		}
		return 0
	})
	o, err := s.Open(t.Context(), "k")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.Close() }()
	if _, err := io.ReadAll(o); err == nil || errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("read during a server failure: %v", err)
	}
	srv.Fail(func(r *http.Request) int { return http.StatusInternalServerError })
	if _, err := s.Stat(t.Context(), "k"); err == nil || errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("Stat during a server failure: %v", err)
	}
	if err := s.Delete(t.Context(), "k"); err == nil {
		t.Fatal("Delete during a server failure succeeded")
	}
	for _, err := range s.List(t.Context(), "") {
		if err == nil {
			t.Fatal("List during a server failure yielded an object")
		}
	}
}

func TestS3ObjectVanishes(t *testing.T) {
	t.Parallel()
	srv := s3test.New(t, "AKIATEST")
	s, bucket := newS3(t, srv)
	mustPut(t, s, "k", []byte("data"))
	o, err := s.Open(t.Context(), "k")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.Close() }()
	srv.SetObject(bucket, "k", []byte("da")) // shrinks after Open
	if _, err := io.ReadAll(o); !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("read of an object that changed: %v", err)
	}
	if err := s.Delete(t.Context(), "k"); err != nil {
		t.Fatal(err)
	}
	o2, err := s.Open(context.Background(), "k")
	if err == nil {
		_ = o2.Close()
		t.Fatal("Open of a deleted object succeeded")
	}
}
