package sealstream

import (
	"bufio"
	"bytes"
	"context"
	"crypto/cipher"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/aurimasniekis/go-x/keyring"
)

// Info describes the header of an opened stream.
type Info struct {
	// Kind and ID are the values the stream was sealed with.
	Kind string
	ID   string
	// KEKID is the ID of the key wrapper the data key was wrapped by.
	KEKID string
}

// Open reads the header of a stream made by [Seal], checks it and returns
// a reader of the plaintext. want.Magic must match the stream's magic
// (empty means [MagicSMBAK1]); a non-empty want.Kind or want.ID must equal
// the stream's, and an empty one accepts any, which [Info] then reports.
// w must be the wrapper (same ID) that sealed the stream.
//
// Open returns [ErrTruncated] when the header is cut short, [ErrInvalid]
// for a bad magic, header, kind or ID or a data key that fails to unwrap,
// [ErrWrongKey] when the (not yet authenticated) header names another key
// wrapper ID than w's,
// [ErrInvalidHeader] for an unusable want.Magic, and any other error w
// returns from Unwrap (for instance an unreachable key service) wrapped.
// ctx is used for Unwrap only; the returned reader does not observe it.
//
// The reader authenticates each frame before returning its bytes, so
// plaintext it has returned is genuine, but the stream is complete only
// when a Read returns io.EOF: until then truncation is not yet known.
// Reads return [ErrTruncated] or [ErrInvalid] (matching errors.Is) for
// truncated, modified, reordered or extended streams and keep returning
// the same error afterwards. An error of src other than io.EOF (a network
// failure, say) is returned wrapped, and matches neither [ErrTruncated] nor
// [ErrInvalid], so a caller can retry it. Info comes from the header, which
// is authenticated only once the first frame has been read. The reader is not safe for concurrent use.
// Info is returned even with some errors, to say what was found.
func Open(ctx context.Context, src io.Reader, w keyring.KeyWrapper, want Header) (io.Reader, Info, error) {
	if err := want.checkMagic(); err != nil {
		return nil, Info{}, err
	}
	magic := want.magic()
	br := bufio.NewReaderSize(src, 256<<10)
	prefix := make([]byte, len(magic)+4)
	if _, err := io.ReadFull(br, prefix); err != nil {
		return nil, Info{}, readError(err, "short header")
	}
	if string(prefix[:len(magic)]) != magic {
		return nil, Info{}, fmt.Errorf("%w: bad magic", ErrInvalid)
	}
	hl := binary.BigEndian.Uint32(prefix[len(magic):])
	if hl == 0 || hl > maxHeader {
		return nil, Info{}, fmt.Errorf("%w: header length %d", ErrInvalid, hl)
	}
	header := make([]byte, hl)
	if _, err := io.ReadFull(br, header); err != nil {
		return nil, Info{}, readError(err, "short header")
	}
	var h wireHeader
	dec := json.NewDecoder(bytes.NewReader(header))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil || h.V != headerV || len(h.Salt) != saltSize || h.Kind == "" || h.ID == "" {
		return nil, Info{}, fmt.Errorf("%w: bad header", ErrInvalid)
	}
	info := Info{Kind: h.Kind, ID: h.ID, KEKID: h.KEKID}
	if (want.Kind != "" && h.Kind != want.Kind) || (want.ID != "" && h.ID != want.ID) {
		return nil, info, fmt.Errorf("%w: stream is %q of %q, want %q of %q", ErrInvalid, h.Kind, h.ID, want.Kind, want.ID)
	}
	if h.KEKID != w.ID() {
		return nil, info, fmt.Errorf("%w: the header names key %q, the wrapper is %q", ErrWrongKey, h.KEKID, w.ID())
	}
	dek, err := w.Unwrap(ctx, h.WrappedDEK, dekAAD(h.Kind, h.ID))
	defer clear(dek)
	if err != nil {
		if errors.Is(err, keyring.ErrDecrypt) || errors.Is(err, keyring.ErrMalformed) {
			return nil, info, fmt.Errorf("%w: cannot unwrap the data key", ErrInvalid)
		}
		return nil, info, fmt.Errorf("sealstream: unwrap data key: %w", err)
	}
	if len(dek) != dekSize {
		return nil, info, fmt.Errorf("%w: data key is %d bytes", ErrInvalid, len(dek))
	}
	aead, err := newAEAD(dek, h.Salt)
	if err != nil {
		return nil, info, err
	}
	return &reader{r: br, aead: aead, aad: headerHash(magic, header)}, info, nil
}

// reader decrypts frames on demand.
type reader struct {
	r     *bufio.Reader
	aead  cipher.AEAD
	aad   []byte
	i     uint64
	buf   []byte // unread plaintext of the current frame
	ct    []byte
	plain []byte
	done  bool
	err   error
}

func (s *reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(s.buf) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		if s.done {
			// Nothing may follow the final frame.
			switch _, err := s.r.ReadByte(); {
			case err == nil:
				s.err = fmt.Errorf("%w: data after the final frame", ErrInvalid)
			case errors.Is(err, io.EOF):
				s.err = io.EOF
			default:
				s.err = fmt.Errorf("sealstream: read: %w", err)
			}
			return 0, s.err
		}
		s.err = s.next()
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	return n, nil
}

// readError classifies an error from reading the sealed stream: an early end
// is [ErrTruncated]; anything else is a failure of the source, which says
// nothing about the stream, so it is wrapped and is not an [ErrInvalid].
func readError(err error, what string) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: %s", ErrTruncated, what)
	}
	return fmt.Errorf("sealstream: read: %w", err)
}

// next reads, authenticates and decrypts the next frame.
func (s *reader) next() error {
	var l [4]byte
	if _, err := io.ReadFull(s.r, l[:]); err != nil {
		return readError(err, "no final frame")
	}
	n := binary.BigEndian.Uint32(l[:])
	over := uint32(s.aead.Overhead())
	if n < over || n > frameMax+over {
		return fmt.Errorf("%w: frame length %d", ErrInvalid, n)
	}
	if cap(s.ct) < int(n) {
		s.ct = make([]byte, n)
	}
	s.ct = s.ct[:n]
	if _, err := io.ReadFull(s.r, s.ct); err != nil {
		return readError(err, fmt.Sprintf("short frame %d", s.i))
	}
	// A frame opens under exactly one of the two flags; the final flag ends the stream.
	pt, err := s.aead.Open(s.plain[:0], frameNonce(s.i, false), s.ct, s.aad)
	if err != nil {
		pt, err = s.aead.Open(s.plain[:0], frameNonce(s.i, true), s.ct, s.aad)
		if err != nil {
			return fmt.Errorf("%w: frame %d does not authenticate", ErrInvalid, s.i)
		}
		s.done = true
	} else if len(pt) != frameMax {
		// Non-final frames are always full.
		return fmt.Errorf("%w: short non-final frame %d", ErrInvalid, s.i)
	}
	s.plain = pt
	s.buf = pt
	s.i++
	return nil
}
