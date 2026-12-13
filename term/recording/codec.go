package recording

import (
	"compress/gzip"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
)

// Codec compresses segment files. The [Writer] encodes each flush as one
// frame: it calls NewWriter, writes the buffered records and closes the
// writer, and appends the frame to the segment file. A codec must therefore
// decode a concatenation of frames as one stream, and a reader must return
// what it decoded before a damaged or incomplete last frame before it
// returns an error: that is how a crash costs at most the last flush.
//
// Ext is the file name suffix of segments in this codec, appended to
// "seg-NNNNNN.jsonl": empty for no compression, otherwise "." followed by
// letters and digits (".gz", ".zst"). Readers pick the codec of each
// segment by its suffix.
//
// When the io.WriteCloser that NewWriter returns also has a
// Reset(io.Writer) method (as *gzip.Writer does), the Writer reuses it for
// later frames instead of calling NewWriter again.
//
// [Zstd] (the default), [Gzip] and [None] are built in; other formats plug in
// by implementing this interface. Implementations must be safe for
// concurrent use: the readers of a recording may run beside its writer.
type Codec interface {
	NewWriter(w io.Writer) io.WriteCloser
	NewReader(r io.Reader) (io.ReadCloser, error)
	Ext() string
}

// Zstd returns the default codec: Zstandard at the default compression
// level (github.com/klauspost/compress/zstd), one zstd frame per flush,
// suffix ".zst". Standard tools read a segment with "zstd -dc". The reader
// accepts frames with a window of up to 8 MiB (the zstd command line tool
// uses at most 8 MiB up to level 19, and this codec 1 MiB); a segment whose
// frame declares more, as "zstd --long" can, is reported as truncated at that
// frame instead of being allocated, so a damaged header cannot cost
// hundreds of megabytes.
func Zstd() Codec { return zstdCodec{} }

// Gzip returns the gzip codec at the default compression level, one gzip
// member per frame, suffix ".gz". Standard tools read a segment with
// "gzip -dc". Pass it to [WithCodec] to write gzip segments; readers
// always understand it.
func Gzip() Codec { return gzipCodec{} }

// None returns the codec that stores records as plain JSON lines, suffix
// "" (segments are named "seg-NNNNNN.jsonl").
func None() Codec { return noneCodec{} }

type zstdCodec struct{}

// NewWriter returns a single-threaded zstd encoder; it has Reset, so the
// Writer reuses it across frames.
func (zstdCodec) NewWriter(w io.Writer) io.WriteCloser {
	// Each flush is one self-contained frame, so a 1 MiB window loses no
	// ratio and holds the encoder's memory down for hosts with many sessions.
	enc, _ := zstd.NewWriter(w, zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(zstdWindow)) // only fails on invalid options; these are valid
	return enc
}

// NewReader returns a single-threaded decoder of concatenated zstd frames
// whose window and memory are capped. The options are valid, so the only
// error NewReader can return is the one Reset(r) finds in a bad first frame;
// it is dropped because the decoder keeps it and the first Read returns it.
func (zstdCodec) NewReader(r io.Reader) (io.ReadCloser, error) {
	dec, _ := zstd.NewReader(r,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(zstdMaxWindow),
		zstd.WithDecoderMaxMemory(zstdMaxMemory),
	)
	return dec.IOReadCloser(), nil
}

const (
	zstdWindow    = 1 << 20  // encoder window
	zstdMaxWindow = 8 << 20  // largest frame window the decoder accepts
	zstdMaxMemory = 64 << 20 // largest decoded size the decoder buffers
)

// Ext returns ".zst".
func (zstdCodec) Ext() string { return ".zst" }

type gzipCodec struct{}

// NewWriter returns a gzip writer at the default level.
func (gzipCodec) NewWriter(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) }

// NewReader returns a multistream gzip reader.
func (gzipCodec) NewReader(r io.Reader) (io.ReadCloser, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("gzip: %w", err)
	}
	return zr, nil
}

// Ext returns ".gz".
func (gzipCodec) Ext() string { return ".gz" }

type noneCodec struct{}

// NewWriter returns w with a no-op Close.
func (noneCodec) NewWriter(w io.Writer) io.WriteCloser { return nopWriteCloser{w} }

// NewReader returns r with a no-op Close.
func (noneCodec) NewReader(r io.Reader) (io.ReadCloser, error) { return io.NopCloser(r), nil }

// Ext returns "".
func (noneCodec) Ext() string { return "" }

type nopWriteCloser struct{ io.Writer }

// Close does nothing.
func (nopWriteCloser) Close() error { return nil }

// validExt reports whether ext is a usable codec suffix.
func validExt(ext string) bool {
	if ext == "" {
		return true
	}
	if len(ext) < 2 || len(ext) > 16 || ext[0] != '.' {
		return false
	}
	for _, c := range ext[1:] {
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum {
			return false
		}
	}
	return true
}
