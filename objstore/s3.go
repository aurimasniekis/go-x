package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"strings"

	"github.com/aurimasniekis/go-x/s3"
)

// S3 is a [Store] on an S3-compatible bucket, through a [s3.Client]. It also
// implements [Lister] but not [Renamer]: S3 cannot move an object without
// copying it.
//
// An upload is a single PUT of at most [s3.MaxPutSize] bytes; when a sha256 is
// given the service verifies it and refuses a mismatch, which is returned as
// [ErrChecksum] and stores nothing. A reader delivers bytes lazily: the first
// Read opens the body at the current offset (a range request when it is not
// the start), and a Seek elsewhere drops the open body. Objects are described
// with a HEAD request when opened and their size bounds every read.
//
// An S3 is safe for concurrent use.
type S3 struct {
	client *s3.Client
	prefix string
}

// S3Option configures [NewS3].
type S3Option func(*S3)

// WithKeyPrefix places every object below prefix in the bucket, so several
// stores can share one bucket. A trailing slash is added when missing and
// leading ones are dropped. The default is no prefix.
func WithKeyPrefix(prefix string) S3Option {
	return func(s *S3) {
		prefix = strings.TrimLeft(prefix, "/")
		if prefix != "" && !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		s.prefix = prefix
	}
}

// NewS3 returns a store over client's bucket. A nil client is a programmer
// error: its methods panic.
func NewS3(client *s3.Client, opts ...S3Option) *S3 {
	s := &S3{client: client}
	for _, o := range opts {
		o(s)
	}
	return s
}

// mapS3 translates a client error: a missing object becomes [ErrNotFound] and
// the service's refusal of a payload hash becomes [ErrChecksum].
func mapS3(key string, err error) error {
	if errors.Is(err, s3.ErrNotFound) {
		return notFound(key)
	}
	var se *s3.Error
	if errors.As(err, &se) && (se.Code == "BadDigest" || se.Code == "XAmzContentSHA256Mismatch") {
		return fmt.Errorf("%w: %s: %w", ErrChecksum, key, err)
	}
	return err
}

// exactReader delivers exactly size bytes from r, failing with [ErrSize] when
// r ends early and ignoring anything beyond.
type exactReader struct {
	r     io.Reader
	left  int64
	key   string
	short bool
}

func (e *exactReader) Read(p []byte) (int, error) {
	if e.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > e.left {
		p = p[:e.left]
	}
	n, err := e.r.Read(p)
	e.left -= int64(n)
	if err == io.EOF && e.left > 0 {
		e.short = true
		return n, fmt.Errorf("%w: %s: reader ended %d bytes early", ErrSize, e.key, e.left)
	}
	if err == io.EOF && n > 0 {
		err = nil
	}
	return n, err
}

// Put implements [Store]. Excess bytes in r beyond size are ignored.
func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64, sum string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	want, err := parseSum(sum)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if size < 0 {
		return fmt.Errorf("%w: %s: negative size %d", ErrSize, key, size)
	}
	er := &exactReader{r: r, left: size, key: key}
	if err := s.client.Put(ctx, s.prefix+key, er, size, want); err != nil {
		if er.short {
			return fmt.Errorf("%w: %s: reader ended early: %w", ErrSize, key, err)
		}
		return mapS3(key, err)
	}
	return nil
}

// Stat implements [Store].
func (s *S3) Stat(ctx context.Context, key string) (Info, error) {
	if err := checkKey(key); err != nil {
		return Info{}, err
	}
	o, err := s.client.Stat(ctx, s.prefix+key)
	if err != nil {
		return Info{}, mapS3(key, err)
	}
	return Info{Key: key, Size: o.Size, ModTime: o.LastModified}, nil
}

// Open implements [Store]. The returned object reads within ctx: canceling
// it aborts the reads.
func (s *S3) Open(ctx context.Context, key string) (Object, error) {
	info, err := s.Stat(ctx, key)
	if err != nil {
		return nil, err
	}
	return &s3Object{ctx: ctx, s: s, info: info}, nil
}

// Delete implements [Store].
func (s *S3) Delete(ctx context.Context, key string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	return mapS3(key, s.client.Delete(ctx, s.prefix+key))
}

// List implements [Lister]: the bucket listing is paged lazily as the loop
// advances.
func (s *S3) List(ctx context.Context, prefix string) iter.Seq2[Info, error] {
	return func(yield func(Info, error) bool) {
		if err := checkPrefix(prefix); err != nil {
			yield(Info{}, err)
			return
		}
		for o, err := range s.client.List(ctx, s.prefix+prefix) {
			if err != nil {
				yield(Info{}, err)
				return
			}
			if !yield(Info{Key: strings.TrimPrefix(o.Key, s.prefix), Size: o.Size, ModTime: o.LastModified}, nil) {
				return
			}
		}
	}
}

// s3Object reads an object lazily; see [S3].
type s3Object struct {
	ctx  context.Context //nolint:containedctx // an open object reads within the context it was opened with, as documented on S3.Open
	s    *S3
	info Info
	off  int64
	body io.ReadCloser
}

// Info implements [Object].
func (o *s3Object) Info() Info { return o.info }

// Read implements [io.Reader].
func (o *s3Object) Read(p []byte) (int, error) {
	if o.off >= o.info.Size {
		return 0, io.EOF
	}
	if o.body == nil {
		var (
			body io.ReadCloser
			err  error
		)
		if o.off == 0 {
			body, _, err = o.s.client.Get(o.ctx, o.s.prefix+o.info.Key)
		} else {
			body, _, err = o.s.client.GetRange(o.ctx, o.s.prefix+o.info.Key, o.off, -1)
		}
		if err != nil {
			return 0, mapS3(o.info.Key, err)
		}
		o.body = body
	}
	if rest := o.info.Size - o.off; int64(len(p)) > rest {
		p = p[:rest]
	}
	n, err := o.body.Read(p)
	o.off += int64(n)
	if err == io.EOF && o.off < o.info.Size {
		return n, fmt.Errorf("%s: %w: the object changed or the connection ended", o.info.Key, io.ErrUnexpectedEOF)
	}
	if err == io.EOF && n > 0 {
		err = nil
	}
	return n, err
}

// Seek implements [io.Seeker]; the next Read after a move is a range request.
func (o *s3Object) Seek(off int64, whence int) (int64, error) {
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = off
	case io.SeekCurrent:
		abs = o.off + off
	case io.SeekEnd:
		abs = o.info.Size + off
	default:
		return 0, fmt.Errorf("%w: invalid whence %d", ErrInvalidOption, whence)
	}
	if abs < 0 {
		return 0, fmt.Errorf("%w: negative seek position", ErrInvalidOption)
	}
	if abs != o.off && o.body != nil {
		_ = o.body.Close()
		o.body = nil
	}
	o.off = abs
	return abs, nil
}

// Close implements [io.Closer], releasing the open response body.
func (o *s3Object) Close() error {
	if o.body == nil {
		return nil
	}
	err := o.body.Close()
	o.body = nil
	return wrap(err)
}
