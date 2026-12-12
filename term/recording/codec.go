package recording

import (
	"compress/gzip"
	"fmt"
	"io"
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
// A zstd codec, for example, wraps github.com/klauspost/compress/zstd in a
// few lines of the application's code; this module stays dependency-free.
// Implementations must be safe for concurrent use: the readers of a
// recording may run beside its writer.
type Codec interface {
	NewWriter(w io.Writer) io.WriteCloser
	NewReader(r io.Reader) (io.ReadCloser, error)
	Ext() string
}

// Gzip returns the default codec: gzip at the default compression level,
// one gzip member per frame, suffix ".gz". Standard tools read a segment
// with "gzip -dc".
func Gzip() Codec { return gzipCodec{} }

// None returns the codec that stores records as plain JSON lines, suffix
// "" (segments are named "seg-NNNNNN.jsonl").
func None() Codec { return noneCodec{} }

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
