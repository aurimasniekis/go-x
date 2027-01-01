package isolation

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
)

// ErrBlobMismatch means that the content of a [Blob] does not have the
// announced size or checksum. [Blob.Transfer] returns it.
var ErrBlobMismatch = errors.New("isolation: blob does not match its size and checksum")

// Blob is content to transfer. Size and SHA256 are checked after the transfer.
type Blob struct {
	Body   io.ReadCloser
	Size   int64
	SHA256 [32]byte
}

// Transfer copies the content to w, checks Size and SHA256, and closes Body.
// It reads at most one byte more than Size. On an error, including
// [ErrBlobMismatch], what w has received must be thrown away.
//
// Transfer does I/O without a context: cancel through the Body or w.
func (b Blob) Transfer(w io.Writer) (err error) {
	if b.Body == nil {
		return fmt.Errorf("%w: no body", ErrBlobMismatch)
	}
	defer func() {
		if cerr := b.Body.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("isolation: close blob: %w", cerr)
		}
	}()
	if b.Size < 0 {
		return fmt.Errorf("%w: negative size", ErrBlobMismatch)
	}

	sum := sha256.New()
	out := io.MultiWriter(w, sum)
	n, err := io.CopyN(out, b.Body, b.Size)
	if errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %d bytes, want %d", ErrBlobMismatch, n, b.Size)
	}
	if err != nil {
		return fmt.Errorf("isolation: transfer blob: %w", err)
	}
	var extra [1]byte
	switch m, err := io.ReadFull(b.Body, extra[:]); {
	case m > 0:
		return fmt.Errorf("%w: more than %d bytes", ErrBlobMismatch, b.Size)
	case !errors.Is(err, io.EOF):
		return fmt.Errorf("isolation: transfer blob: %w", err)
	}
	if [32]byte(sum.Sum(nil)) != b.SHA256 {
		return fmt.Errorf("%w: wrong checksum", ErrBlobMismatch)
	}
	return nil
}
