package objstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"iter"
	"strings"
	"time"
	"unicode/utf8"
)

// wrap adds the package prefix to an error from the standard library.
func wrap(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("objstore: %w", err)
}

// maxKeyLen is the longest key any store accepts, in bytes (the S3 limit).
const maxKeyLen = 1024

// Errors returned by the stores and helpers of this package. Test for them
// with [errors.Is]; the concrete error wraps them with the key.
var (
	// ErrNotFound means an object does not exist. It also matches
	// [fs.ErrNotExist] through [errors.Is].
	ErrNotFound error = notFoundError{}

	// ErrChecksum means content does not match its SHA-256, or a SHA-256
	// given to [Store.Put] is malformed. A put that fails this way leaves
	// nothing behind and keeps an object that was already stored under the
	// key.
	ErrChecksum = errors.New("objstore: content does not match its SHA-256")

	// ErrSize means the reader given to [Store.Put] delivered fewer bytes
	// than the declared size (or, for [Local], more).
	ErrSize = errors.New("objstore: content size does not match")

	// ErrInvalidKey means a key (or a CAS content address) is not valid: see
	// [Store] for the rules.
	ErrInvalidKey = errors.New("objstore: invalid key")

	// ErrInvalidOption means an argument or option value is not valid, such
	// as a nil callback.
	ErrInvalidOption = errors.New("objstore: invalid option")

	// ErrTooLarge means content given to [CAS.Write] is longer than the
	// limit.
	ErrTooLarge = errors.New("objstore: content exceeds the size limit")
)

type notFoundError struct{}

func (notFoundError) Error() string { return "objstore: object not found" }

// Is makes ErrNotFound match fs.ErrNotExist.
func (notFoundError) Is(target error) bool { return target == fs.ErrNotExist }

func notFound(key string) error { return fmt.Errorf("%w: %s", ErrNotFound, key) }

// Info describes a stored object.
type Info struct {
	// Key is the object's key.
	Key string `json:"key"`
	// Size is the content length in bytes.
	Size int64 `json:"size"`
	// ModTime is when the object was last written, in UTC. A put that
	// replaces an object refreshes it.
	ModTime time.Time `json:"mod_time"`
}

// Object is an open stored object: a seekable reader over its content. It
// must be closed. An Object is not safe for concurrent use.
type Object interface {
	io.ReadSeekCloser
	// Info returns the object's key, size and modification time as they were
	// when it was opened.
	Info() Info
}

// Store keeps immutable-style blobs under slash-separated keys. Implementations
// are [Local] and [S3]; wrappers such as [Verified] implement it too. All
// implementations are safe for concurrent use.
//
// A key is 1 to 1024 bytes of valid UTF-8 without NUL, made of non-empty
// segments separated by "/", none of which is "." or "..". It has no leading
// or trailing slash. Every method returns an error wrapping [ErrInvalidKey]
// for a key that breaks these rules.
//
// Listing and renaming are optional: see [Lister] and [Renamer].
type Store interface {
	// Put stores size bytes read from r as key, replacing an existing object
	// atomically: readers see the old or the new content, and a failed put
	// leaves the old object in place and nothing else behind.
	//
	// sha256 is the content's SHA-256 in lower-case hex. When it is not
	// empty, the content must hash to it, otherwise Put fails with
	// [ErrChecksum] and stores nothing. An empty sha256 skips the check
	// (and, on [S3], the server-side check too). A malformed sha256 fails
	// with [ErrChecksum]. A reader that delivers fewer than size bytes fails
	// with [ErrSize].
	Put(ctx context.Context, key string, r io.Reader, size int64, sha256 string) error
	// Open opens key for reading. A missing key returns [ErrNotFound].
	Open(ctx context.Context, key string) (Object, error)
	// Stat describes key without reading it. A missing key returns
	// [ErrNotFound].
	Stat(ctx context.Context, key string) (Info, error)
	// Delete removes key. Deleting a missing key succeeds.
	Delete(ctx context.Context, key string) error
}

// Lister is implemented by stores that can list their objects: [Local] and
// [S3] do, and [Verified] passes it through.
type Lister interface {
	// List yields the objects whose key starts with prefix (a plain string
	// prefix, not a folder), in key order. An empty prefix lists everything.
	// A failure is yielded as the last element with a zero [Info]; stopping
	// the loop early stops the work.
	List(ctx context.Context, prefix string) iter.Seq2[Info, error]
}

// Renamer is implemented by stores that can move an object without copying
// it: [Local] does ([S3] cannot, and does not implement it).
type Renamer interface {
	// Rename moves the object from to to, replacing an existing object at to.
	// A missing from returns [ErrNotFound].
	Rename(ctx context.Context, from, to string) error
}

// checkKey returns an error wrapping [ErrInvalidKey] when key is not valid.
func checkKey(key string) error {
	switch {
	case key == "":
		return fmt.Errorf("%w: empty key", ErrInvalidKey)
	case len(key) > maxKeyLen:
		return fmt.Errorf("%w: %d bytes, limit %d", ErrInvalidKey, len(key), maxKeyLen)
	case !utf8.ValidString(key):
		return fmt.Errorf("%w: not valid UTF-8", ErrInvalidKey)
	case strings.ContainsRune(key, 0):
		return fmt.Errorf("%w: contains NUL", ErrInvalidKey)
	}
	for seg := range strings.SplitSeq(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: %q has an empty, \".\" or \"..\" segment", ErrInvalidKey, key)
		}
	}
	return nil
}

// checkPrefix returns an error wrapping [ErrInvalidKey] when prefix cannot
// match valid keys: it may end mid-segment or in a slash, but its complete
// segments follow the key rules.
func checkPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if len(prefix) > maxKeyLen || !utf8.ValidString(prefix) || strings.ContainsRune(prefix, 0) {
		return fmt.Errorf("%w: invalid prefix", ErrInvalidKey)
	}
	complete := prefix[:strings.LastIndexByte(prefix, '/')+1]
	if strings.HasPrefix(prefix, "/") || strings.Contains(complete, "//") {
		return fmt.Errorf("%w: prefix %q has an empty segment", ErrInvalidKey, prefix)
	}
	for seg := range strings.SplitSeq(strings.TrimSuffix(complete, "/"), "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("%w: prefix %q has a %q segment", ErrInvalidKey, prefix, seg)
		}
	}
	return nil
}

// parseSum decodes a lower-case hex SHA-256; "" returns nil, meaning "do not
// verify".
func parseSum(sum string) ([]byte, error) {
	if sum == "" {
		return nil, nil
	}
	if !validSum(sum) {
		return nil, fmt.Errorf("%w: malformed sha256 %q", ErrChecksum, sum)
	}
	b, err := hex.DecodeString(sum)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed sha256 %q", ErrChecksum, sum)
	}
	return b, nil
}

// validSum reports whether s is 64 lower-case hex digits.
func validSum(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// contentSum returns the SHA-256 a key names: its last segment, when that is
// a lower-case hex SHA-256 (the layout [CAS] uses).
func contentSum(key string) (string, bool) {
	last := key[strings.LastIndexByte(key, '/')+1:]
	return last, validSum(last)
}

// copyN copies up to limit bytes from src to dst in chunks, stopping when ctx
// ends. It returns the number of bytes copied.
func copyN(ctx context.Context, dst io.Writer, src io.Reader, limit int64) (int64, error) {
	buf := make([]byte, 32<<10)
	var total int64
	for total < limit {
		if err := ctx.Err(); err != nil {
			return total, wrap(err)
		}
		chunk := buf
		if rest := limit - total; rest < int64(len(chunk)) {
			chunk = chunk[:rest]
		}
		n, rerr := src.Read(chunk)
		if n > 0 {
			w, werr := dst.Write(chunk[:n])
			total += int64(w)
			if werr != nil {
				return total, wrap(werr)
			}
		}
		if errors.Is(rerr, io.EOF) {
			return total, nil
		}
		if rerr != nil {
			return total, wrap(rerr)
		}
	}
	return total, nil
}

// Verified wraps s so that content is checked against its SHA-256 where the
// store can know it:
//
//   - A key is content addressed when its last segment is a lower-case hex
//     SHA-256, as in the layout of [CAS]. Put to such a key checks the
//     content against that address: an empty sha256 means the address, and a
//     different one fails with [ErrChecksum]. Other keys pass through.
//   - Open of a content-addressed key returns an [Object] whose read that
//     reaches the end of the content fails with [ErrChecksum] (and returns
//     none of that read's bytes) when the content does not hash to the
//     address, once per pass from the start. Reads after a seek to a
//     position other than the start cannot be checked and pass through.
//     Other keys are not checked on read.
//
// The result implements [Lister] and [Renamer] when s does. It is safe for
// concurrent use when s is.
func Verified(s Store) Store {
	v := &verifiedStore{Store: s}
	l, isL := s.(Lister)
	r, isR := s.(Renamer)
	switch {
	case isL && isR:
		return struct {
			*verifiedStore
			Lister
			Renamer
		}{v, l, r}
	case isL:
		return struct {
			*verifiedStore
			Lister
		}{v, l}
	case isR:
		return struct {
			*verifiedStore
			Renamer
		}{v, r}
	}
	return v
}

type verifiedStore struct{ Store }

// Put implements [Store] with the checks described on [Verified].
func (v *verifiedStore) Put(ctx context.Context, key string, r io.Reader, size int64, sum string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	if addr, ok := contentSum(key); ok {
		switch sum {
		case "":
			sum = addr
		case addr:
		default:
			return fmt.Errorf("%w: %s: the key names a different SHA-256", ErrChecksum, key)
		}
	}
	return v.Store.Put(ctx, key, r, size, sum)
}

// Open implements [Store] with the checks described on [Verified].
func (v *verifiedStore) Open(ctx context.Context, key string) (Object, error) {
	o, err := v.Store.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	if addr, ok := contentSum(key); ok {
		return verify(o, addr), nil
	}
	return o, nil
}

// verify wraps o so a sequential read of the whole content from its start
// fails with [ErrChecksum] when it does not hash to sum.
func verify(o Object, sum string) Object {
	return &verifiedObject{Object: o, sum: sum, h: sha256.New(), size: o.Info().Size, active: true}
}

type verifiedObject struct {
	Object
	sum    string
	h      hash.Hash
	size   int64
	pos    int64
	active bool // every byte from 0 to pos has been hashed, and the check has not run yet
}

// Read implements [io.Reader], failing with [ErrChecksum] where a full pass ends on damaged content.
func (v *verifiedObject) Read(p []byte) (int, error) {
	n, err := v.Object.Read(p)
	if v.active {
		_, _ = v.h.Write(p[:n])
	}
	v.pos += int64(n)
	// The check runs on reaching the size, not on io.EOF: readers bounded by
	// the size (http.ServeContent) never see EOF.
	if v.active && v.pos >= v.size && (err == nil || errors.Is(err, io.EOF)) {
		v.active = false
		if !bytes.Equal([]byte(hex.EncodeToString(v.h.Sum(nil))), []byte(v.sum)) {
			return 0, fmt.Errorf("%w: %s", ErrChecksum, v.Info().Key)
		}
	}
	return n, err //nolint:wrapcheck // io.Reader contract: io.EOF must reach the caller unwrapped
}

// Seek implements [io.Seeker], tracking whether a full pass can still be checked.
func (v *verifiedObject) Seek(off int64, whence int) (int64, error) {
	p, err := v.Object.Seek(off, whence)
	if err != nil {
		return p, wrap(err)
	}
	switch {
	case p == 0:
		v.h.Reset()
		v.active = true
	case p != v.pos:
		v.active = false
	}
	v.pos = p
	return p, nil
}
