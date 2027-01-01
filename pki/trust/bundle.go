package trust

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"
)

// Limits on the input that is read as a bundle.
const (
	// MaxBundleBytes is the largest PEM input that [ParsePEM] and [FromImage]
	// read.
	MaxBundleBytes = 4 << 20
	// MaxCertificates is the largest number of certificates in a [Bundle].
	MaxCertificates = 4096
)

// Errors returned by this package.
var (
	// ErrPrivateKey reports input or output that holds a private key.
	ErrPrivateKey = errors.New("trust: input holds a private key")
	// ErrNoCertificates reports input without a single certificate.
	ErrNoCertificates = errors.New("trust: no certificates")
	// ErrInvalidCertificate reports a certificate or a PEM block that cannot be
	// read.
	ErrInvalidCertificate = errors.New("trust: invalid certificate")
	// ErrTooLarge reports input over [MaxBundleBytes] or [MaxCertificates].
	ErrTooLarge = errors.New("trust: bundle too large")
	// ErrEmptyBundle reports an empty [Bundle] where certificates are needed.
	ErrEmptyBundle = errors.New("trust: empty bundle")
)

// errNotCA is wrapped into [ErrInvalidCertificate].
var errNotCA = errors.New("trust: not a CA certificate")

// privateKeyMarker matches the first line of every PEM private key block,
// including blocks too broken for the PEM decoder to return.
var privateKeyMarker = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY`)

// Bundle is an immutable set of public root certificates. It holds each
// certificate once, in an order that depends only on the certificates, so two
// bundles of the same set give the same bytes and the same [Bundle.Digest].
//
// Expired certificates are kept as they are: programs refuse chains through
// them themselves, and dropping them would make the content depend on the
// time. [Bundle.Expired] lists them.
//
// Every certificate is a CA certificate: its basic constraints say so. A server
// certificate is not taken as a root, and neither is a certificate without
// basic constraints, such as a version 1 one.
//
// The zero Bundle is empty and is refused by everything that writes files. A
// Bundle is safe for concurrent use.
type Bundle struct {
	certs   []entry // sorted by fingerprint, without duplicates
	skipped int     // certificates of an image that could not be read
}

type entry struct {
	sum [sha256.Size]byte
	der []byte
}

// New returns a bundle of roots. It copies the certificates, and keeps one of
// those that are byte for byte the same. No roots give the zero Bundle.
//
// It returns [ErrInvalidCertificate] for a nil certificate, one without a
// readable DER encoding in its Raw field or one that is not a CA certificate,
// and [ErrTooLarge] for more than [MaxCertificates].
func New(roots ...*x509.Certificate) (Bundle, error) {
	entries := make([]entry, 0, len(roots))
	for i, root := range roots {
		if root == nil {
			return Bundle{}, fmt.Errorf("%w: root %d is nil", ErrInvalidCertificate, i)
		}
		der := bytes.Clone(root.Raw)
		if err := checkCA(der); err != nil {
			return Bundle{}, fmt.Errorf("%w: root %d: %w", ErrInvalidCertificate, i, err)
		}
		entries = append(entries, newEntry(der))
	}
	return newBundle(entries, 0)
}

// ParsePEM reads a bundle of CERTIFICATE blocks. Text between the blocks, such
// as the comments of a system bundle, is ignored, unless it contains
// "-----BEGIN ": that counts as a block that cannot be read.
//
// It returns [ErrPrivateKey] if b holds a private key block of any kind,
// [ErrInvalidCertificate] for a broken block, another kind of block, a
// certificate that crypto/x509 refuses or one that is not a CA certificate, [ErrNoCertificates] if there is none,
// and [ErrTooLarge] over [MaxBundleBytes] or [MaxCertificates].
func ParsePEM(b []byte) (Bundle, error) {
	return parsePEM(b, false)
}

// parsePEM reads b. With lenient set, certificates and blocks that cannot be
// read are counted and left out instead of refused. A private key is refused
// either way.
func parsePEM(b []byte, lenient bool) (Bundle, error) {
	if len(b) > MaxBundleBytes {
		return Bundle{}, fmt.Errorf("%w: over %d bytes", ErrTooLarge, MaxBundleBytes)
	}
	if privateKeyMarker.Match(b) {
		return Bundle{}, ErrPrivateKey
	}
	// A byte order mark would hide the first block from the decoder.
	b = bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})
	// Wherever it stands: a block that is indented, or that follows another
	// without a line break, is not read by the decoder and must not go unnoticed.
	begins := bytes.Count(b, []byte("-----BEGIN "))
	var entries []entry
	blocks, skipped := 0, 0
	for rest := b; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		blocks++
		if block.Type != "CERTIFICATE" {
			if !lenient {
				return Bundle{}, fmt.Errorf("%w: block %d is not a CERTIFICATE block", ErrInvalidCertificate, blocks)
			}
			skipped++
			continue
		}
		if err := checkCA(block.Bytes); err != nil {
			if !lenient {
				return Bundle{}, fmt.Errorf("%w: block %d: %w", ErrInvalidCertificate, blocks, err)
			}
			skipped++
			continue
		}
		if len(entries) == MaxCertificates {
			return Bundle{}, fmt.Errorf("%w: over %d certificates", ErrTooLarge, MaxCertificates)
		}
		entries = append(entries, newEntry(block.Bytes))
	}
	// The decoder passes over a block it cannot read.
	if broken := begins - blocks; broken > 0 {
		if !lenient {
			return Bundle{}, fmt.Errorf("%w: broken PEM block", ErrInvalidCertificate)
		}
		skipped += broken
	}
	if len(entries) == 0 {
		return Bundle{}, ErrNoCertificates
	}
	return newBundle(entries, skipped)
}

// checkCA reads a certificate and checks that it is one of a CA.
func checkCA(der []byte) error {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return err //nolint:wrapcheck // the caller wraps it
	}
	if !cert.BasicConstraintsValid || !cert.IsCA {
		return fmt.Errorf("%w: %s", errNotCA, strconv.Quote(cert.Subject.String()))
	}
	return nil
}

func newEntry(der []byte) entry {
	return entry{sum: sha256.Sum256(der), der: der}
}

func newBundle(entries []entry, skipped int) (Bundle, error) {
	compare := func(a, b entry) int { return bytes.Compare(a.sum[:], b.sum[:]) }
	slices.SortFunc(entries, compare)
	entries = slices.CompactFunc(entries, func(a, b entry) bool { return a.sum == b.sum })
	if len(entries) > MaxCertificates {
		return Bundle{}, fmt.Errorf("%w: over %d certificates", ErrTooLarge, MaxCertificates)
	}
	if len(entries) == 0 {
		entries = nil
	}
	return Bundle{certs: entries, skipped: skipped}, nil
}

// With returns the union of b and other. Neither is changed. The result can
// hold more than [MaxCertificates], and its [Bundle.Skipped] is the sum of
// both.
func (b Bundle) With(other Bundle) Bundle {
	entries := slices.Concat(b.certs, other.certs)
	slices.SortFunc(entries, func(x, y entry) int { return bytes.Compare(x.sum[:], y.sum[:]) })
	entries = slices.CompactFunc(entries, func(x, y entry) bool { return x.sum == y.sum })
	return Bundle{certs: entries, skipped: b.skipped + other.skipped}
}

// Len is the number of certificates.
func (b Bundle) Len() int { return len(b.certs) }

// Skipped is the number of certificates and blocks of an image's bundle that
// [FromImage] left out: those it could not read and those that are not CA
// certificates. It is 0 for bundles made by [New]
// and [ParsePEM].
func (b Bundle) Skipped() int { return b.skipped }

// PEM returns the certificates as CERTIFICATE blocks. It is nil for an empty
// bundle.
func (b Bundle) PEM() []byte {
	var out []byte
	for _, c := range b.certs {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.der})...)
	}
	return out
}

// Digest identifies the set of certificates: the SHA-256 over them in hex. It
// is "" for an empty bundle.
func (b Bundle) Digest() string {
	if len(b.certs) == 0 {
		return ""
	}
	h := sha256.New()
	for _, c := range b.certs {
		writeField(h.Write, c.der)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// writeField writes data preceded by its length, so that a sequence of fields
// has one reading.
func writeField(write func([]byte) (int, error), data []byte) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(data)))
	_, _ = write(n[:]) // a hash does not fail
	_, _ = write(data)
}

// Certificates returns the certificates. Each call returns new values that the
// caller may change.
func (b Bundle) Certificates() []*x509.Certificate {
	if len(b.certs) == 0 {
		return nil
	}
	out := make([]*x509.Certificate, 0, len(b.certs))
	for _, c := range b.certs {
		cert, err := x509.ParseCertificate(bytes.Clone(c.der))
		if err != nil {
			continue // every entry was parsed when it was added
		}
		out = append(out, cert)
	}
	return out
}

// Expired returns the certificates whose validity ended before at.
func (b Bundle) Expired(at time.Time) []*x509.Certificate {
	return slices.DeleteFunc(b.Certificates(), func(c *x509.Certificate) bool {
		return !c.NotAfter.Before(at)
	})
}
