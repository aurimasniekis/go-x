package objstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
)

// TransferOption configures [Copy] and [Migrate].
type TransferOption func(*transfer)

type transfer struct {
	tmpDir       string
	removeSource bool
	dryRun       bool
	progress     func(key string, copied bool)
}

func newTransfer(opts []TransferOption) *transfer {
	t := &transfer{}
	for _, o := range opts {
		o(t)
	}
	return t
}

// WithTempDir sets the directory for the temporary file [Copy] and [Migrate]
// spool an object in when its key does not name its SHA-256. The default is
// [os.TempDir].
func WithTempDir(dir string) TransferOption { return func(t *transfer) { t.tmpDir = dir } }

// WithRemoveSource makes [Migrate] delete each object from the source once it
// is in the destination with the same size. Off by default.
func WithRemoveSource(remove bool) TransferOption {
	return func(t *transfer) { t.removeSource = remove }
}

// WithDryRun makes [Migrate] count what it would copy and delete without
// changing either store. Off by default.
func WithDryRun(dry bool) TransferOption { return func(t *transfer) { t.dryRun = dry } }

// WithProgress sets a function [Migrate] calls after each object, with
// whether it was copied (false: already in the destination). It runs on the
// caller's goroutine.
func WithProgress(fn func(key string, copied bool)) TransferOption {
	return func(t *transfer) { t.progress = fn }
}

// Copy copies the object key from src to dst, replacing any object at dst, and
// checks its integrity on the way.
//
// When key is content addressed (its last segment is a SHA-256, as in [CAS])
// the object is streamed straight through and dst verifies it against the
// address. Otherwise it is first spooled into a temporary file (see
// [WithTempDir]) to learn its SHA-256, then uploaded with it, so a copy that
// is damaged in transit is refused. A missing key returns [ErrNotFound]; a
// content mismatch returns [ErrChecksum] and leaves dst untouched.
func Copy(ctx context.Context, dst, src Store, key string, opts ...TransferOption) error {
	_, err := copyObject(ctx, dst, src, key, newTransfer(opts))
	return err
}

func copyObject(ctx context.Context, dst, src Store, key string, t *transfer) (int64, error) {
	o, err := src.Open(ctx, key)
	if err != nil {
		return 0, err
	}
	defer func() { _ = o.Close() }()
	size := o.Info().Size
	if sum, ok := contentSum(key); ok {
		if err := dst.Put(ctx, key, o, size, sum); err != nil {
			return 0, fmt.Errorf("copy %s: %w", key, err)
		}
		return size, nil
	}
	f, err := os.CreateTemp(t.tmpDir, "objstore-copy-*")
	if err != nil {
		return 0, fmt.Errorf("copy %s: %w", key, err)
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	h := sha256.New()
	n, err := copyN(ctx, io.MultiWriter(f, h), o, size+1)
	if err != nil {
		return 0, fmt.Errorf("copy %s: %w", key, err)
	}
	if n != size {
		return 0, fmt.Errorf("copy %s: %w: read %d bytes, want %d", key, ErrSize, n, size)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, fmt.Errorf("copy %s: %w", key, err)
	}
	if err := dst.Put(ctx, key, f, size, hex.EncodeToString(h.Sum(nil))); err != nil {
		return 0, fmt.Errorf("copy %s: %w", key, err)
	}
	return size, nil
}

// MigrateReport is the outcome of [Migrate].
type MigrateReport struct {
	// Copied counts the objects copied to the destination (or that would be,
	// in a dry run).
	Copied int
	// Bytes is the total size of the copied objects.
	Bytes int64
	// Present counts the objects already in the destination with the same
	// size.
	Present int
	// Removed counts the objects deleted from the source (or that would be).
	Removed int
}

// Migrate copies every object of src whose key starts with prefix and that dst
// lacks, or holds with another size, into dst, using [Copy]. It is
// idempotent: an interrupted run is simply repeated. Nothing may write the
// stores meanwhile if the result is to be exact.
//
// src must implement [Lister]; otherwise Migrate returns an error wrapping
// [errors.ErrUnsupported]. It returns an error wrapping [ErrInvalidOption]
// when src and dst are the same store. On a failure it returns the report so
// far with the error. See [WithRemoveSource], [WithDryRun], [WithProgress] and
// [WithTempDir].
func Migrate(ctx context.Context, dst, src Store, prefix string, opts ...TransferOption) (MigrateReport, error) {
	var rep MigrateReport
	lister, ok := src.(Lister)
	if !ok {
		return rep, fmt.Errorf("objstore: migrate: source %T cannot list its objects: %w", src, errors.ErrUnsupported)
	}
	if sameStore(dst, src) {
		return rep, fmt.Errorf("%w: the source and the destination are the same store", ErrInvalidOption)
	}
	t := newTransfer(opts)
	for info, err := range lister.List(ctx, prefix) {
		if err != nil {
			return rep, fmt.Errorf("objstore: migrate: list %q: %w", prefix, err)
		}
		if err := ctx.Err(); err != nil {
			return rep, wrap(err)
		}
		have, err := dst.Stat(ctx, info.Key)
		copied := false
		switch {
		case err == nil && have.Size == info.Size:
			rep.Present++
		case err != nil && !errors.Is(err, ErrNotFound):
			return rep, fmt.Errorf("objstore: migrate: check %s: %w", info.Key, err)
		default:
			if !t.dryRun {
				if _, err := copyObject(ctx, dst, src, info.Key, t); err != nil {
					return rep, err
				}
			}
			copied = true
			rep.Copied++
			rep.Bytes += info.Size
		}
		if t.progress != nil {
			t.progress(info.Key, copied)
		}
		if t.removeSource {
			if !t.dryRun {
				if err := src.Delete(ctx, info.Key); err != nil {
					return rep, fmt.Errorf("objstore: migrate: remove %s from the source: %w", info.Key, err)
				}
			}
			rep.Removed++
		}
	}
	return rep, nil
}

// sameStore reports whether a and b are the same store value, without
// panicking on uncomparable dynamic types.
func sameStore(a, b Store) bool {
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	return ta == tb && ta.Comparable() && a == b
}
