package sealstream

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/keyring"
)

// MagicSMBAK1 is the magic of the SMBAK1 format, the default of
// [Header.Magic]: the ASCII text "SMBAK1", a newline and a zero byte.
const MagicSMBAK1 = "SMBAK1\n\x00"

// Header names a sealed stream. It is bound into the stream: [Open] fails
// unless the stream was sealed with the same Kind and ID, so a stream
// cannot be moved to another place and still open.
//
// The zero value is not valid for [Seal]: Kind and ID are required.
type Header struct {
	// Magic is the 4 to 32 bytes that start the stream and are covered by
	// every frame's authentication. Empty means [MagicSMBAK1]. A stream
	// opens only with the magic it was sealed with.
	Magic string
	// Kind says what the stream holds, for example "manifest" or
	// "file:path/in/backup". Required by [Seal], which rejects invalid UTF-8
	// with [ErrInvalidHeader] (the header is JSON); empty in [Open] accepts
	// any.
	Kind string
	// ID identifies the object the stream belongs to, for example a backup
	// ID. Required by [Seal], which rejects invalid UTF-8 with
	// [ErrInvalidHeader]; empty in [Open] accepts any.
	ID string
}

func (h Header) magic() string {
	if h.Magic == "" {
		return MagicSMBAK1
	}
	return h.Magic
}

func (h Header) checkMagic() error {
	if n := len(h.magic()); n < minMagic || n > maxMagic {
		return fmt.Errorf("%w: magic is %d bytes, want %d to %d", ErrInvalidHeader, n, minMagic, maxMagic)
	}
	return nil
}

// SealOption configures [Seal].
type SealOption func(*sealConfig)

type sealConfig struct {
	rand io.Reader
}

// WithRand sets the source of the random data key and salt. The default
// is crypto/rand. Use it only for deterministic tests: a predictable
// source breaks the encryption. A nil reader makes [Seal] return
// [ErrInvalidOption].
func WithRand(r io.Reader) SealOption {
	return func(c *sealConfig) {
		if r == nil {
			c.rand = errReader{}
			return
		}
		c.rand = r
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, ErrInvalidOption }

// Seal reads src to the end and writes it to dst as a sealed stream: the
// magic, a JSON header with a fresh data key wrapped by w, and frames of
// up to 64 KiB, each authenticated with ChaCha20-Poly1305 under a key
// derived from the data key. The header's Kind and ID are bound to the
// wrapped key and to every frame, and the last frame carries a final flag,
// so [Open] detects truncation, appended data, reordered or substituted
// frames and any modification.
//
// Seal checks ctx before each frame and passes it to w.Wrap. It returns
// the error of reading src, writing dst or wrapping the key, ctx.Err()
// when canceled, [ErrInvalidHeader] for an unusable h and
// [ErrInvalidOption] for a bad option. dst may hold a partial stream after
// an error; discard it.
//
// Memory use is a few frames regardless of the size of src. Seal is safe
// to call concurrently as long as dst and src are not shared.
func Seal(ctx context.Context, dst io.Writer, src io.Reader, w keyring.KeyWrapper, h Header, opts ...SealOption) error {
	cfg := sealConfig{rand: rand.Reader}
	for _, o := range opts {
		o(&cfg)
	}
	if err := h.checkMagic(); err != nil {
		return err
	}
	if h.Kind == "" || h.ID == "" {
		return fmt.Errorf("%w: kind and ID are required", ErrInvalidHeader)
	}
	if !utf8.ValidString(h.Kind) || !utf8.ValidString(h.ID) {
		return fmt.Errorf("%w: kind and ID must be valid UTF-8", ErrInvalidHeader)
	}
	dek := make([]byte, dekSize)
	defer clear(dek)
	salt := make([]byte, saltSize)
	if _, err := io.ReadFull(cfg.rand, dek); err != nil {
		return randError(err)
	}
	if _, err := io.ReadFull(cfg.rand, salt); err != nil {
		return randError(err)
	}
	wrapped, err := w.Wrap(ctx, dek, dekAAD(h.Kind, h.ID))
	if err != nil {
		return fmt.Errorf("sealstream: wrap data key: %w", err)
	}
	header, err := json.Marshal(wireHeader{V: headerV, Kind: h.Kind, ID: h.ID, KEKID: w.ID(), Salt: salt, WrappedDEK: wrapped})
	if err != nil {
		return fmt.Errorf("sealstream: encode header: %w", err)
	}
	if len(header) > maxHeader {
		return fmt.Errorf("%w: header is %d bytes, limit %d", ErrInvalidHeader, len(header), maxHeader)
	}
	aead, err := newAEAD(dek, salt)
	if err != nil {
		return err
	}
	aad := headerHash(h.magic(), header)

	bw := bufio.NewWriterSize(dst, 256<<10)
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(header)))
	for _, part := range [][]byte{[]byte(h.magic()), l[:], header} {
		if _, err := bw.Write(part); err != nil {
			return fmt.Errorf("sealstream: write header: %w", err)
		}
	}

	// Read one frame ahead so the last frame can carry the final flag.
	cur := make([]byte, frameMax)
	next := make([]byte, frameMax)
	n, err := readFrame(src, cur)
	if err != nil {
		return err
	}
	ct := make([]byte, 0, frameMax+aead.Overhead())
	for i := uint64(0); ; i++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("sealstream: %w", err)
		}
		final := n < frameMax
		var m int
		if !final {
			if m, err = readFrame(src, next); err != nil {
				return err
			}
			final = m == 0
		}
		ct = aead.Seal(ct[:0], frameNonce(i, final), cur[:n], aad)
		binary.BigEndian.PutUint32(l[:], uint32(len(ct)))
		if _, err := bw.Write(l[:]); err != nil {
			return fmt.Errorf("sealstream: write frame: %w", err)
		}
		if _, err := bw.Write(ct); err != nil {
			return fmt.Errorf("sealstream: write frame: %w", err)
		}
		if final {
			if err := bw.Flush(); err != nil {
				return fmt.Errorf("sealstream: write frame: %w", err)
			}
			return nil
		}
		cur, next, n = next, cur, m
	}
}

// readFrame fills buf from src as far as the stream goes. A short read at
// the end of src is not an error.
func readFrame(src io.Reader, buf []byte) (int, error) {
	n, err := io.ReadFull(src, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return n, fmt.Errorf("sealstream: read source: %w", err)
	}
	return n, nil
}

func randError(err error) error {
	if errors.Is(err, ErrInvalidOption) {
		return fmt.Errorf("%w: WithRand needs a reader", ErrInvalidOption)
	}
	return fmt.Errorf("sealstream: random data: %w", err)
}
