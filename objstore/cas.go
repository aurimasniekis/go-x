package objstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"strings"
	"time"
)

// casPrefix is the key prefix of content-addressed blobs.
const casPrefix = "sha256/"

// defaultRefreshAfter is how old stored content may be before a write of the
// same bytes stores it again, refreshing its modification time.
const defaultRefreshAfter = 30 * time.Minute

// CASOption configures a [CAS] built with [NewCAS].
type CASOption func(*CAS)

// WithClock sets the clock a [CAS] uses to decide whether stored content is
// old enough to be refreshed. The default is [time.Now].
func WithClock(now func() time.Time) CASOption { return func(c *CAS) { c.now = now } }

// WithSpoolDir sets the directory where [CAS.Write] spools the content while
// it learns its SHA-256. The default is [os.TempDir].
func WithSpoolDir(dir string) CASOption { return func(c *CAS) { c.spool = dir } }

// WithRefreshAfter sets how old stored content must be before [CAS.Write]
// stores the same bytes again to refresh its modification time (so that
// [CAS.GC] does not remove content a recent write relies on). The default is
// 30 minutes; zero keeps the default and a negative value makes [NewCAS] fail.
func WithRefreshAfter(d time.Duration) CASOption { return func(c *CAS) { c.refresh = d } }

// CAS is content-addressed storage on a [Store]: each blob is kept once, as
// sha256/<aa>/<sha256 hex>, however many times it is written, and read back
// verified. Reference tracking is the caller's: [CAS.GC] removes old blobs that
// the caller says nothing refers to.
//
// The zero value with Store set works and uses the defaults of the options.
// A CAS is safe for concurrent use when its Store is.
type CAS struct {
	// Store holds the blobs. It is required.
	Store Store

	now     func() time.Time
	spool   string
	refresh time.Duration
}

// NewCAS returns a CAS over store. It returns an error wrapping
// [ErrInvalidOption] when store is nil or WithRefreshAfter is negative.
func NewCAS(store Store, opts ...CASOption) (*CAS, error) {
	if store == nil {
		return nil, fmt.Errorf("%w: nil store", ErrInvalidOption)
	}
	c := &CAS{Store: store}
	for _, o := range opts {
		o(c)
	}
	if c.refresh < 0 {
		return nil, fmt.Errorf("%w: refresh age must be positive", ErrInvalidOption)
	}
	return c, nil
}

func (c *CAS) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *CAS) refreshAfter() time.Duration {
	if c.refresh > 0 {
		return c.refresh
	}
	return defaultRefreshAfter
}

// Key returns the store key of the blob with the given SHA-256 (lower-case
// hex), or an error wrapping [ErrInvalidKey] when sum is not one.
func (c *CAS) Key(sum string) (string, error) {
	if !validSum(sum) {
		return "", fmt.Errorf("%w: %q is not a SHA-256", ErrInvalidKey, sum)
	}
	return casPrefix + sum[:2] + "/" + sum, nil
}

// Write streams r into the store, at most max bytes (max <= 0 means no
// limit), and returns the content's SHA-256 (lower-case hex) and size. Content
// that is already stored is not uploaded again, except to refresh a copy older
// than the refresh age (see [WithRefreshAfter]). It returns [ErrTooLarge] when
// r holds more than max bytes. The content is spooled to a temporary file
// first, so memory use is constant.
func (c *CAS) Write(ctx context.Context, r io.Reader, limitBytes int64) (string, int64, error) {
	f, err := os.CreateTemp(c.spool, "objstore-cas-*")
	if err != nil {
		return "", 0, fmt.Errorf("objstore: cas: %w", err)
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	limit := int64(1<<63 - 1)
	if limitBytes > 0 {
		limit = limitBytes + 1
	}
	h := sha256.New()
	n, err := copyN(ctx, io.MultiWriter(f, h), r, limit)
	if err != nil {
		return "", 0, fmt.Errorf("objstore: cas: %w", err)
	}
	if limitBytes > 0 && n > limitBytes {
		return "", 0, ErrTooLarge
	}
	sum := hex.EncodeToString(h.Sum(nil))
	key, _ := c.Key(sum)
	info, err := c.Store.Stat(ctx, key)
	switch {
	case err == nil && info.Size == n && c.clock().Sub(info.ModTime) < c.refreshAfter():
		return sum, n, nil
	case err != nil && !errors.Is(err, ErrNotFound):
		return "", 0, fmt.Errorf("objstore: cas: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", 0, fmt.Errorf("objstore: cas: %w", err)
	}
	if err := c.Store.Put(ctx, key, f, n, sum); err != nil {
		return "", 0, fmt.Errorf("objstore: cas: %w", err)
	}
	return sum, n, nil
}

// Open opens the blob with the given SHA-256. A missing blob returns
// [ErrNotFound]; a malformed sum returns [ErrInvalidKey]. A read of the whole
// content from its start fails with [ErrChecksum] when the stored bytes do not
// hash to sum (see [Verified]).
func (c *CAS) Open(ctx context.Context, sum string) (Object, error) {
	key, err := c.Key(sum)
	if err != nil {
		return nil, err
	}
	o, err := c.Store.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	return verify(o, sum), nil
}

// Remove deletes the blob unless it was written or refreshed at or after
// before, and reports whether it did. A missing blob is not an error.
func (c *CAS) Remove(ctx context.Context, sum string, before time.Time) (bool, error) {
	key, err := c.Key(sum)
	if err != nil {
		return false, err
	}
	info, err := c.Store.Stat(ctx, key)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if !info.ModTime.Before(before) {
		return false, nil
	}
	return true, c.Store.Delete(ctx, key)
}

// Sums yields the SHA-256 of every stored blob with its [Info]. The Store must
// implement [Lister]; otherwise the sequence yields one error wrapping
// [errors.ErrUnsupported]. Objects under the CAS prefix that are not blobs are
// skipped.
func (c *CAS) Sums(ctx context.Context) iter.Seq2[Info, error] {
	return func(yield func(Info, error) bool) {
		l, ok := c.Store.(Lister)
		if !ok {
			yield(Info{}, fmt.Errorf("objstore: cas: store %T cannot list its objects: %w", c.Store, errors.ErrUnsupported))
			return
		}
		for info, err := range l.List(ctx, casPrefix) {
			if err != nil {
				yield(Info{}, err)
				return
			}
			if sum, ok := contentSum(info.Key); !ok || info.Key != casPrefix+sum[:2]+"/"+sum {
				continue
			}
			if !yield(info, nil) {
				return
			}
		}
	}
}

// GC removes every blob that was last written before before and that
// referenced reports as unreferenced, and returns how many it removed. A
// blob is removed only when both hold, so referenced content and recent
// writes survive.
//
// referenced must not be nil (that returns [ErrInvalidOption]); it receives a
// blob's SHA-256. Pick before at least twice the refresh age (see
// [WithRefreshAfter]) in the past, for example an hour: a [CAS.Write] of
// content that is already stored does not touch it for the refresh age, so a
// younger cutoff could delete a blob a write has just relied on. The Store
// must implement [Lister], otherwise GC returns an error wrapping
// [errors.ErrUnsupported].
func (c *CAS) GC(ctx context.Context, before time.Time, referenced func(sum string) bool) (int, error) {
	if referenced == nil {
		return 0, fmt.Errorf("%w: nil referenced function", ErrInvalidOption)
	}
	removed := 0
	for info, err := range c.Sums(ctx) {
		if err != nil {
			return removed, err
		}
		if !info.ModTime.Before(before) {
			continue
		}
		sum := info.Key[strings.LastIndexByte(info.Key, '/')+1:]
		if referenced(sum) {
			continue
		}
		if err := c.Store.Delete(ctx, info.Key); err != nil {
			return removed, fmt.Errorf("objstore: cas: remove %s: %w", sum, err)
		}
		removed++
	}
	return removed, nil
}
