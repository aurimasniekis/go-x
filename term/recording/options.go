package recording

import (
	"io"
	"os"
	"slices"
	"time"
)

// File is a segment file the [Writer] appends to. Open's default creates an
// *os.File; [WithCreate] substitutes another, for example one that fails
// like a full disk in a test.
type File interface {
	io.Writer
	Sync() error
	Close() error
}

// Defaults of the [Writer].
const (
	// DefaultSegmentBytes is the compressed size after which the Writer
	// starts a new segment.
	DefaultSegmentBytes = 8 << 20
	// DefaultSegmentAge is the age after which the Writer starts a new
	// segment.
	DefaultSegmentAge = 5 * time.Minute
	// DefaultRetry is the first wait after a write failure before
	// [Writer.Add] tries the disk again. The wait doubles after each
	// failure in a row, up to maxRetry (or the configured wait, when that
	// is longer).
	DefaultRetry = 5 * time.Second
	// FlushBytes is the size of buffered records at which Add and Append
	// flush on their own. Call [Writer.Flush] on a timer (once a second,
	// say) so quiet output reaches the disk too.
	FlushBytes = 64 << 10

	maxRetry = time.Minute
)

// Option configures [Open], and the readers [Scan], [Read] and [Tail]
// (which use only [WithCodec]).
type Option func(*config)

type config struct {
	infix     string
	codec     Codec
	extra     []Codec
	maxBytes  int64
	segBytes  int64
	segAge    time.Duration
	now       func() time.Time
	create    func(path string) (File, error)
	resumeSeq uint64
	resumeSeg int
	retry     time.Duration
	// sync syncs a file or directory; tests replace it to inject faults.
	sync func(path string, dir bool) error
}

func newConfig(opts []Option) config {
	c := config{
		infix:    DefaultSegmentSuffix,
		codec:    Zstd(),
		segBytes: DefaultSegmentBytes,
		segAge:   DefaultSegmentAge,
		now:      time.Now,
		create:   createFile,
		retry:    DefaultRetry,
		sync:     syncPath,
	}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	return c
}

// codecs returns the codecs readers know, by suffix: None, Gzip and Zstd, then
// those given with WithCodec (a later one with the same suffix wins).
func (c *config) codecs() map[string]Codec {
	m := map[string]Codec{"": None(), ".gz": Gzip(), ".zst": Zstd()}
	for _, x := range c.extra {
		m[x.Ext()] = x
	}
	return m
}

// infixes returns the segment suffixes readers accept: the built-in ones,
// then the configured one.
func (c *config) infixes() []string {
	out := []string{DefaultSegmentSuffix, legacySegmentSuffix}
	if !slices.Contains(out, c.infix) {
		out = append(out, c.infix)
	}
	return out
}

// WithSegmentSuffix sets the segment suffix the [Writer] puts between the
// number and the codec suffix: segments are named "seg-NNNNNN" + suffix +
// codec suffix ([DefaultSegmentSuffix], ".jsonl", gives
// "seg-000001.jsonl.zst"; ".smrec" gives "seg-000001.smrec.zst", the names
// go-spaceman recordings use). The suffix is "." followed by letters and
// digits. Readers ([Scan], [Read], [Tail], [Open]) accept ".jsonl",
// ".smrec" and the suffix given here, so a directory that mixes them reads
// as one recording. Open returns an error wrapping [ErrInvalid] for an
// unusable suffix; the empty string is ignored.
func WithSegmentSuffix(suffix string) Option {
	return func(c *config) {
		if suffix != "" {
			c.infix = suffix
		}
	}
}

// WithCodec sets the codec new segments are written in (default [Zstd])
// and teaches readers its suffix. Readers always know [None], [Gzip] and [Zstd], so
// a recording whose codec changed between writers reads as one. A nil codec
// is ignored.
func WithCodec(c Codec) Option {
	return func(cfg *config) {
		if c != nil {
			cfg.codec = c
			cfg.extra = append(cfg.extra, c)
		}
	}
}

// WithMaxBytes bounds the total compressed size of the recording (a quota),
// counting segments already in the directory. When a flush would pass it,
// the Writer drops the buffered records, writes a KindTrunc record with Why
// "quota" (see [Writer.Truncation]) and stores nothing more but a close
// record. 0, the default, is unlimited.
func WithMaxBytes(n int64) Option {
	return func(c *config) { c.maxBytes = max(n, 0) }
}

// WithSegmentLimits sets when the Writer starts a new segment: once the
// current one holds maxBytes compressed bytes or is maxAge old, checked at
// each flush. A value <= 0 keeps its default ([DefaultSegmentBytes],
// [DefaultSegmentAge]).
func WithSegmentLimits(maxBytes int64, maxAge time.Duration) Option {
	return func(c *config) {
		if maxBytes > 0 {
			c.segBytes = maxBytes
		}
		if maxAge > 0 {
			c.segAge = maxAge
		}
	}
}

// WithClock sets the clock that stamps records and times segments and
// retries (default time.Now). A nil clock is ignored.
func WithClock(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.now = now
		}
	}
}

// WithCreate sets how segment files are created. The default creates the
// file exclusively with mode 0600. create receives the full path of a file
// that must not exist yet. A nil function is ignored.
func WithCreate(create func(path string) (File, error)) Option {
	return func(c *config) {
		if create != nil {
			c.create = create
		}
	}
}

// WithResume continues a recording whose earlier segments are no longer in
// the directory (archived elsewhere): the next record is numbered above
// seq and the next segment above segment, or above what the directory
// holds when that is higher. Stored starts at seq.
func WithResume(seq uint64, segment int) Option {
	return func(c *config) {
		c.resumeSeq = seq
		c.resumeSeg = max(segment, 0)
	}
}

// WithRetry sets the first wait after a write failure before [Writer.Add]
// tries a new segment (default [DefaultRetry]). A value <= 0 keeps the
// default.
func WithRetry(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.retry = d
		}
	}
}

func createFile(path string) (File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:wrapcheck // path is built from the directory and a segment name; Open wraps the error
}
