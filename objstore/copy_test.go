package objstore_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/objstore"
	"github.com/aurimasniekis/go-x/s3/s3test"
)

func TestCopy(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("copy me "), 1000)
	sum := sumOf(data)
	tests := []struct {
		name string
		key  string
	}{
		{"plain key is spooled", "docs/plain.bin"},
		{"addressed key is streamed", "blobs/" + sum[:2] + "/" + sum},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := s3test.New(t, "AKIATEST")
			s3store, _ := newS3(t, srv)
			src, dst := newLocal(t), s3store
			mustPut(t, src, tt.key, data)
			if err := objstore.Copy(t.Context(), dst, src, tt.key, objstore.WithTempDir(t.TempDir())); err != nil {
				t.Fatal(err)
			}
			if got := mustRead(t, dst, tt.key); !bytes.Equal(got, data) {
				t.Fatalf("copied content differs (%d bytes)", len(got))
			}
			// And back, from S3 to local.
			back := newLocal(t)
			if err := objstore.Copy(t.Context(), back, dst, tt.key); err != nil {
				t.Fatal(err)
			}
			if got := mustRead(t, back, tt.key); !bytes.Equal(got, data) {
				t.Fatal("copy back differs")
			}
		})
	}
}

func TestCopyErrors(t *testing.T) {
	t.Parallel()
	t.Run("missing source", func(t *testing.T) {
		t.Parallel()
		err := objstore.Copy(t.Context(), newLocal(t), newLocal(t), "nope")
		if !errors.Is(err, objstore.ErrNotFound) {
			t.Fatalf("Copy = %v, want ErrNotFound", err)
		}
	})
	t.Run("damaged addressed source", func(t *testing.T) {
		t.Parallel()
		src, dst := newLocal(t), newLocal(t)
		key := "blobs/" + sumOf([]byte("what it should be"))
		if err := src.Put(t.Context(), key, strings.NewReader("something else"), 14, ""); err != nil {
			t.Fatal(err)
		}
		if err := objstore.Copy(t.Context(), dst, src, key); !errors.Is(err, objstore.ErrChecksum) {
			t.Fatalf("Copy = %v, want ErrChecksum", err)
		}
		if _, err := dst.Stat(t.Context(), key); !errors.Is(err, objstore.ErrNotFound) {
			t.Fatalf("a refused copy left an object: %v", err)
		}
	})
	t.Run("bad temp directory", func(t *testing.T) {
		t.Parallel()
		src, dst := newLocal(t), newLocal(t)
		mustPut(t, src, "k", []byte("x"))
		if err := objstore.Copy(t.Context(), dst, src, "k", objstore.WithTempDir("/nonexistent/dir")); err == nil {
			t.Fatal("Copy with an unusable temp directory succeeded")
		}
	})
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		src, dst := newLocal(t), newLocal(t)
		mustPut(t, src, "k", []byte("x"))
		ctx, cancel := withCancel(t)
		cancel()
		if err := objstore.Copy(ctx, dst, src, "k"); err == nil {
			t.Fatal("Copy with a canceled context succeeded")
		}
	})
}

func TestMigrate(t *testing.T) {
	t.Parallel()
	srv := s3test.New(t, "AKIATEST")
	src := newLocal(t)
	dst, _ := newS3(t, srv)
	files := map[string]string{
		"a/one": "1", "a/two": "22", "b/three": "333", "blobs/" + sumOf([]byte("cas")): "cas",
	}
	for k, v := range files {
		mustPut(t, src, k, []byte(v))
	}
	// "a/two" is already in the destination with the same size, "b/three"
	// with another one.
	mustPut(t, dst, "a/two", []byte("22"))
	mustPut(t, dst, "b/three", []byte("x"))

	var progress []string
	rep, err := objstore.Migrate(t.Context(), dst, src, "", objstore.WithDryRun(true), objstore.WithRemoveSource(true),
		objstore.WithProgress(func(key string, copied bool) {
			if copied {
				progress = append(progress, key)
			}
		}))
	if err != nil {
		t.Fatal(err)
	}
	if want := (objstore.MigrateReport{Copied: 3, Bytes: 1 + 3 + 3, Present: 1, Removed: 4}); rep != want {
		t.Fatalf("dry run report = %+v, want %+v", rep, want)
	}
	if !slices.Equal(progress, []string{"a/one", "b/three", "blobs/" + sumOf([]byte("cas"))}) {
		t.Fatalf("progress = %v", progress)
	}
	if got := keysOf(t, src, ""); len(got) != 4 {
		t.Fatalf("a dry run removed from the source: %v", got)
	}
	if got := mustRead(t, dst, "b/three"); string(got) != "x" {
		t.Fatalf("a dry run changed the destination: %q", got)
	}

	rep, err = objstore.Migrate(t.Context(), dst, src, "", objstore.WithTempDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if want := (objstore.MigrateReport{Copied: 3, Bytes: 7, Present: 1}); rep != want {
		t.Fatalf("report = %+v, want %+v", rep, want)
	}
	for k, v := range files {
		if got := mustRead(t, dst, k); string(got) != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	// Idempotent, and removing the source this time.
	rep, err = objstore.Migrate(t.Context(), dst, src, "a/", objstore.WithRemoveSource(true))
	if err != nil {
		t.Fatal(err)
	}
	if want := (objstore.MigrateReport{Present: 2, Removed: 2}); rep != want {
		t.Fatalf("second report = %+v, want %+v", rep, want)
	}
	if got := keysOf(t, src, ""); len(got) != 2 {
		t.Fatalf("source after removal = %v", got)
	}
}

func TestMigrateErrors(t *testing.T) {
	t.Parallel()
	t.Run("source cannot list", func(t *testing.T) {
		t.Parallel()
		_, err := objstore.Migrate(t.Context(), newLocal(t), bare{newLocal(t)}, "")
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("Migrate = %v, want errors.ErrUnsupported", err)
		}
	})
	t.Run("same store", func(t *testing.T) {
		t.Parallel()
		l := newLocal(t)
		if _, err := objstore.Migrate(t.Context(), l, l, "", objstore.WithRemoveSource(true)); !errors.Is(err, objstore.ErrInvalidOption) {
			t.Fatalf("Migrate = %v, want ErrInvalidOption", err)
		}
	})
	t.Run("invalid prefix", func(t *testing.T) {
		t.Parallel()
		if _, err := objstore.Migrate(t.Context(), newLocal(t), newLocal(t), "../x"); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Fatalf("Migrate = %v, want ErrInvalidKey", err)
		}
	})
	t.Run("destination refuses", func(t *testing.T) {
		t.Parallel()
		src := newLocal(t)
		mustPut(t, src, "k", []byte("x"))
		rep, err := objstore.Migrate(t.Context(), failingStore{newLocal(t)}, src, "")
		if err == nil || rep.Copied != 0 {
			t.Fatalf("Migrate = %+v, %v", rep, err)
		}
	})
	t.Run("destination check fails", func(t *testing.T) {
		t.Parallel()
		src := newLocal(t)
		mustPut(t, src, "k", []byte("x"))
		if _, err := objstore.Migrate(t.Context(), statFails{newLocal(t)}, src, ""); err == nil {
			t.Fatal("Migrate succeeded")
		}
	})
	t.Run("source delete fails", func(t *testing.T) {
		t.Parallel()
		src := deleteFails{newLocal(t)}
		mustPut(t, src, "k", []byte("x"))
		if _, err := objstore.Migrate(t.Context(), newLocal(t), src, "", objstore.WithRemoveSource(true)); err == nil {
			t.Fatal("Migrate succeeded")
		}
	})
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		src := newLocal(t)
		mustPut(t, src, "k", []byte("x"))
		ctx, cancel := withCancel(t)
		cancel()
		if _, err := objstore.Migrate(ctx, newLocal(t), src, ""); err == nil {
			t.Fatal("Migrate with a canceled context succeeded")
		}
	})
}
