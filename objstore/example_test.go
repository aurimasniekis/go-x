package objstore_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/objstore"
	"github.com/aurimasniekis/go-x/s3/s3test"
)

// exampleTB is the part of testing.TB an Example can offer: cleanups run when
// the example ends.
type exampleTB struct {
	testing.TB
	cleanups []func()
}

func (e *exampleTB) Helper()                   {}
func (e *exampleTB) Cleanup(f func())          { e.cleanups = append(e.cleanups, f) }
func (e *exampleTB) Fatalf(f string, a ...any) { panic(fmt.Sprintf(f, a...)) }
func (e *exampleTB) close() {
	for _, f := range slices.Backward(e.cleanups) {
		f()
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func tempDir() (string, func()) {
	dir := must(os.MkdirTemp("", "objstore-example-*"))
	return dir, func() { _ = os.RemoveAll(dir) }
}

// A Store keeps blobs under slash-separated keys. Put takes the content, its
// size and its SHA-256; a wrong SHA-256 stores nothing and returns
// ErrChecksum.
func Example() {
	ctx := context.Background()
	dir, cleanup := tempDir()
	defer cleanup()
	store := must(objstore.NewLocal(dir))

	data := []byte("hello, blob store")
	h := sha256.Sum256(data)
	if err := store.Put(ctx, "greetings/en.txt", bytes.NewReader(data), int64(len(data)), hex.EncodeToString(h[:])); err != nil {
		panic(err)
	}

	obj := must(store.Open(ctx, "greetings/en.txt"))
	defer func() { _ = obj.Close() }()
	// Objects seek, so ranges and http.ServeContent work.
	must(obj.Seek(-4, io.SeekEnd))
	tail := must(io.ReadAll(obj))
	fmt.Printf("%s (%d bytes total)\n", tail, obj.Info().Size)

	bad := store.Put(ctx, "greetings/fr.txt", strings.NewReader("bonjour"), 7, hex.EncodeToString(h[:]))
	_, statErr := store.Stat(ctx, "greetings/fr.txt")
	fmt.Println(errors.Is(bad, objstore.ErrChecksum), errors.Is(statErr, objstore.ErrNotFound))
	// Output:
	// tore (17 bytes total)
	// true true
}

// NewLocal keeps objects as files below a directory. It also implements the
// optional Lister and Renamer interfaces, which you reach with a type
// assertion.
func ExampleNewLocal() {
	ctx := context.Background()
	dir, cleanup := tempDir()
	defer cleanup()
	store := must(objstore.NewLocal(dir))
	for _, key := range []string{"logs/b", "logs/a", "other/c"} {
		if err := store.Put(ctx, key, strings.NewReader("x"), 1, ""); err != nil {
			panic(err)
		}
	}

	if r, ok := any(store).(objstore.Renamer); ok {
		if err := r.Rename(ctx, "other/c", "logs/c"); err != nil {
			panic(err)
		}
	}
	for info, err := range store.List(ctx, "logs/") {
		if err != nil {
			panic(err)
		}
		fmt.Println(info.Key, info.Size)
	}
	// Output:
	// logs/a 1
	// logs/b 1
	// logs/c 1
}

// NewS3 puts the same interface over a bucket. This example runs against the
// fake service of the s3 module's s3test package; in production pass a client
// from s3.New. S3 implements Lister but not Renamer.
func ExampleNewS3() {
	t := &exampleTB{}
	defer t.close()
	ctx := context.Background()
	srv := s3test.New(t, "AKIAEXAMPLE")
	store := objstore.NewS3(srv.Client(t, "blobs", true), objstore.WithKeyPrefix("app"))

	if err := store.Put(ctx, "a/b.txt", strings.NewReader("in the cloud"), 12, ""); err != nil {
		panic(err)
	}
	fmt.Println(srv.Keys("blobs"))
	_, canRename := any(store).(objstore.Renamer)
	fmt.Println(canRename)
	// Output:
	// [app/a/b.txt]
	// false
}

// Verified checks content-addressed keys: a read that reaches the end of
// damaged content fails with ErrChecksum instead of delivering it.
func ExampleVerified() {
	ctx := context.Background()
	dir, cleanup := tempDir()
	defer cleanup()
	local := must(objstore.NewLocal(dir))
	h := sha256.Sum256([]byte("what the key promises"))
	key := "blobs/" + hex.EncodeToString(h[:])

	// Something else got stored under the address behind the store's back.
	if err := local.Put(ctx, key, strings.NewReader("something else"), 14, ""); err != nil {
		panic(err)
	}

	obj := must(objstore.Verified(local).Open(ctx, key))
	defer func() { _ = obj.Close() }()
	_, err := io.ReadAll(obj)
	fmt.Println(errors.Is(err, objstore.ErrChecksum))
	// Output: true
}

// Migrate copies everything below a prefix from one store to another, with
// the checks of Copy, and is safe to repeat: objects already there are
// counted, not copied again.
func ExampleMigrate() {
	ctx := context.Background()
	srcDir, cleanupSrc := tempDir()
	defer cleanupSrc()
	dstDir, cleanupDst := tempDir()
	defer cleanupDst()
	src, dst := must(objstore.NewLocal(srcDir)), must(objstore.NewLocal(dstDir))
	for _, key := range []string{"keep/a", "keep/b", "skip/c"} {
		if err := src.Put(ctx, key, strings.NewReader(key), int64(len(key)), ""); err != nil {
			panic(err)
		}
	}

	report := must(objstore.Migrate(ctx, dst, src, "keep/"))
	fmt.Printf("copied %d, already there %d\n", report.Copied, report.Present)
	report = must(objstore.Migrate(ctx, dst, src, "keep/"))
	fmt.Printf("copied %d, already there %d\n", report.Copied, report.Present)
	// Output:
	// copied 2, already there 0
	// copied 0, already there 2
}

// Copy copies a single object, from any store to any other.
func ExampleCopy() {
	ctx := context.Background()
	srcDir, cleanupSrc := tempDir()
	defer cleanupSrc()
	dstDir, cleanupDst := tempDir()
	defer cleanupDst()
	src, dst := must(objstore.NewLocal(srcDir)), must(objstore.NewLocal(dstDir))
	if err := src.Put(ctx, "report.txt", strings.NewReader("quarterly"), 9, ""); err != nil {
		panic(err)
	}
	if err := objstore.Copy(ctx, dst, src, "report.txt"); err != nil {
		panic(err)
	}
	obj := must(dst.Open(ctx, "report.txt"))
	defer func() { _ = obj.Close() }()
	fmt.Println(string(must(io.ReadAll(obj))))
	// Output: quarterly
}

// A CAS stores each distinct content once, however often it is written, and
// GC removes blobs that are old and that nothing refers to.
func ExampleCAS() {
	ctx := context.Background()
	dir, cleanup := tempDir()
	defer cleanup()
	cas := &objstore.CAS{Store: must(objstore.NewLocal(dir))}

	sum1, size, _ := cas.Write(ctx, strings.NewReader("same bytes"), 1<<20)
	sum2, _, _ := cas.Write(ctx, strings.NewReader("same bytes"), 1<<20)
	fmt.Println(sum1 == sum2, size)

	obj := must(cas.Open(ctx, sum1))
	defer func() { _ = obj.Close() }()
	fmt.Println(string(must(io.ReadAll(obj))))
	// Output:
	// true 10
	// same bytes
}

// GC removes the blobs written before a cutoff that the caller no longer
// references. Choose the cutoff well in the past, at least twice the refresh
// age (an hour by default is plenty).
func ExampleCAS_GC() {
	ctx := context.Background()
	dir, cleanup := tempDir()
	defer cleanup()
	cas := &objstore.CAS{Store: must(objstore.NewLocal(dir))}
	keep, _, _ := cas.Write(ctx, strings.NewReader("still used"), 0)
	cas.Write(ctx, strings.NewReader("orphan"), 0) //nolint:errcheck // example

	// Pretend a day has passed: everything written so far counts as old.
	cutoff := time.Now().Add(time.Hour)
	removed := must(cas.GC(ctx, cutoff, func(sum string) bool { return sum == keep }))
	fmt.Println("removed", removed)
	_, err := cas.Open(ctx, keep)
	fmt.Println("kept:", err == nil)
	// Output:
	// removed 1
	// kept: true
}
