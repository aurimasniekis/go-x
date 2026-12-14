package sealstream_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sealstream"
)

const (
	frameMax = 65536
	tagSize  = 16
	magicLen = len(sealstream.MagicSMBAK1)
	id1      = "bkp_00000000000000000000000001"
	id2      = "bkp_00000000000000000000000002"
	kindDB   = "file:db/main.sqlite"
)

func newWrapper(tb testing.TB) *keyring.LocalWrapper {
	tb.Helper()
	w, err := keyring.NewLocalWrapper(keyring.GenerateKEK())
	if err != nil {
		tb.Fatal(err)
	}
	return w
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func seal(tb testing.TB, w keyring.KeyWrapper, data []byte, h sealstream.Header) []byte {
	tb.Helper()
	var b bytes.Buffer
	if err := sealstream.Seal(tb.Context(), &b, bytes.NewReader(data), w, h); err != nil {
		tb.Fatal(err)
	}
	return b.Bytes()
}

func open(tb testing.TB, w keyring.KeyWrapper, sealed []byte, want sealstream.Header) ([]byte, error) {
	tb.Helper()
	r, _, err := sealstream.Open(tb.Context(), bytes.NewReader(sealed), w, want)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// headerEnd is the offset of the first frame of a stream with the default magic.
func headerEnd(sealed []byte) int {
	return magicLen + 4 + int(binary.BigEndian.Uint32(sealed[magicLen:]))
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	for _, n := range []int{0, 1, frameMax - 1, frameMax, frameMax + 1, 3 * frameMax, 3*frameMax + 7} {
		t.Run(strings.Join([]string{"size", itoa(n)}, "-"), func(t *testing.T) {
			t.Parallel()
			data := randBytes(n)
			sealed := seal(t, w, data, sealstream.Header{Kind: kindDB, ID: id1})
			if n >= 16 && bytes.Contains(sealed, data[:min(n, 64)]) {
				t.Fatal("plaintext visible in the sealed stream")
			}
			frames := max(1, (n+frameMax-1)/frameMax)
			want := headerEnd(sealed) + 4*frames + n + tagSize*frames
			if len(sealed) != want {
				t.Fatalf("sealed length %d, want %d", len(sealed), want)
			}
			got, err := open(t, w, sealed, sealstream.Header{Kind: kindDB, ID: id1})
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("round trip: %v (%d bytes back)", err, len(got))
			}
		})
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestInfoAndWildcards(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	sealed := seal(t, w, []byte("x"), sealstream.Header{Kind: "manifest", ID: id1})
	r, info, err := sealstream.Open(t.Context(), bytes.NewReader(sealed), w, sealstream.Header{})
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != "manifest" || info.ID != id1 || info.KEKID != w.ID() {
		t.Errorf("info = %+v", info)
	}
	if b, err := io.ReadAll(r); err != nil || string(b) != "x" {
		t.Errorf("read = %q, %v", b, err)
	}
}

func TestCustomMagic(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	h := sealstream.Header{Magic: "XBAK9\n\x00", Kind: "k", ID: "i"}
	sealed := seal(t, w, []byte("data"), h)
	if !bytes.HasPrefix(sealed, []byte(h.Magic)) {
		t.Fatal("stream does not start with the magic")
	}
	if got, err := open(t, w, sealed, h); err != nil || string(got) != "data" {
		t.Fatalf("open = %q, %v", got, err)
	}
	// The default magic does not open it, and neither does a different one.
	for _, m := range []string{"", "XBAK8\n\x00"} {
		if _, err := open(t, w, sealed, sealstream.Header{Magic: m}); !errors.Is(err, sealstream.ErrInvalid) {
			t.Errorf("magic %q: %v", m, err)
		}
	}
}

func TestRejects(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	data := randBytes(3*frameMax + 100)
	h := sealstream.Header{Kind: kindDB, ID: id1}
	sealed := seal(t, w, data, h)
	start := headerEnd(sealed)
	frame := 4 + frameMax + tagSize

	clone := func() []byte { return append([]byte(nil), sealed...) }
	concat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	frames := func(i int) []byte { return sealed[start+i*frame : start+(i+1)*frame] }

	other := seal(t, w, data, sealstream.Header{Kind: kindDB, ID: id2})
	bit := func(pos int) []byte { b := clone(); b[pos] ^= 0x40; return b }

	tests := []struct {
		name   string
		stream []byte
		want   error
	}{
		{"empty", nil, sealstream.ErrTruncated},
		{"cut in magic", sealed[:3], sealstream.ErrTruncated},
		{"cut in header", sealed[:magicLen+4+20], sealstream.ErrTruncated},
		{"cut in frame header", sealed[:start+2], sealstream.ErrTruncated},
		{"cut in frame", sealed[:start+frame/2], sealstream.ErrTruncated},
		{"cut last byte", sealed[:len(sealed)-1], sealstream.ErrTruncated},
		{"final frame dropped", sealed[:start+3*frame], sealstream.ErrTruncated},
		{"all frames dropped", sealed[:start], sealstream.ErrTruncated},
		{"first frame dropped", concat(sealed[:start], sealed[start+frame:]), sealstream.ErrInvalid},
		{"middle frame dropped", concat(sealed[:start], frames(0), frames(2), sealed[start+3*frame:]), sealstream.ErrInvalid},
		{"frames swapped", concat(sealed[:start], frames(1), frames(0), frames(2), sealed[start+3*frame:]), sealstream.ErrInvalid},
		{"frame repeated", concat(sealed[:start], frames(0), frames(0), frames(1), frames(2), sealed[start+3*frame:]), sealstream.ErrInvalid},
		{"byte appended", append(clone(), 0), sealstream.ErrInvalid},
		{"frame appended", concat(sealed, frames(0)), sealstream.ErrInvalid},
		{"final frame repeated", concat(sealed, sealed[start+3*frame:]), sealstream.ErrInvalid},
		{"bit flip in magic", bit(2), sealstream.ErrInvalid},
		{"bit flip in header", bit(magicLen + 4 + 3), sealstream.ErrInvalid},
		{"bit flip in frame length", bit(start + 3), sealstream.ErrInvalid},
		{"bit flip in first frame", bit(start + 100), sealstream.ErrInvalid},
		{"bit flip in tag", bit(start + frame - 1), sealstream.ErrInvalid},
		{"bit flip in final frame", bit(len(sealed) - 5), sealstream.ErrInvalid},
		{"header of another object", concat(other[:headerEnd(other)], sealed[start:]), sealstream.ErrInvalid},
		{"zero header length", concat(sealed[:magicLen], []byte{0, 0, 0, 0}, sealed[start:]), sealstream.ErrInvalid},
		{"huge header length", concat(sealed[:magicLen], []byte{0, 0, 0xff, 0xff}, sealed[start:]), sealstream.ErrInvalid},
		{"header is not JSON", concat([]byte(sealstream.MagicSMBAK1), []byte{0, 0, 0, 3}, []byte("abc")), sealstream.ErrInvalid},
		{"frame too short", concat(sealed[:start], []byte{0, 0, 0, 3, 1, 2, 3}), sealstream.ErrInvalid},
		{"frame too long", concat(sealed[:start], []byte{0, 1, 0, 17}), sealstream.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := open(t, w, tt.stream, h)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if errors.Is(tt.want, sealstream.ErrTruncated) && !errors.Is(err, sealstream.ErrInvalid) {
				t.Errorf("a truncation must also be ErrInvalid: %v", err)
			}
		})
	}
}

func TestOpenChecks(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	sealed := seal(t, w, []byte("data"), sealstream.Header{Kind: kindDB, ID: id1})
	tests := []struct {
		name string
		w    keyring.KeyWrapper
		want sealstream.Header
		err  error
	}{
		{"wrong kind", w, sealstream.Header{Kind: "manifest", ID: id1}, sealstream.ErrInvalid},
		{"wrong path", w, sealstream.Header{Kind: "file:other", ID: id1}, sealstream.ErrInvalid},
		{"wrong id", w, sealstream.Header{Kind: kindDB, ID: id2}, sealstream.ErrInvalid},
		{"other kek", newWrapper(t), sealstream.Header{Kind: kindDB, ID: id1}, sealstream.ErrWrongKey},
		{"short magic", w, sealstream.Header{Magic: "abc"}, sealstream.ErrInvalidHeader},
		{"long magic", w, sealstream.Header{Magic: strings.Repeat("m", 33)}, sealstream.ErrInvalidHeader},
		{"same id different key", fixedID{w, "kek-2"}, sealstream.Header{}, sealstream.ErrWrongKey},
		{"same id wrong key", fixedID{newWrapper(t), w.ID()}, sealstream.Header{}, sealstream.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := open(t, tt.w, sealed, tt.want)
			if !errors.Is(err, tt.err) {
				t.Fatalf("err = %v, want %v", err, tt.err)
			}
		})
	}
}

// fixedID reports another ID than the wrapper it delegates to.
type fixedID struct {
	keyring.KeyWrapper
	id string
}

func (f fixedID) ID() string { return f.id }

// failing is a wrapper whose Wrap and Unwrap fail with the given errors.
type failing struct {
	keyring.KeyWrapper
	wrapErr, unwrapErr error
}

func (f failing) Wrap(ctx context.Context, key, aad []byte) ([]byte, error) {
	if f.wrapErr != nil {
		return nil, f.wrapErr
	}
	return f.KeyWrapper.Wrap(ctx, key, aad)
}

func (f failing) Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error) {
	if f.unwrapErr != nil {
		return nil, f.unwrapErr
	}
	return f.KeyWrapper.Unwrap(ctx, wrapped, aad)
}

var errBoom = errors.New("boom")

func TestWrapperErrors(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	h := sealstream.Header{Kind: "k", ID: "i"}

	err := sealstream.Seal(t.Context(), io.Discard, strings.NewReader("x"), failing{w, errBoom, nil}, h)
	if !errors.Is(err, errBoom) {
		t.Errorf("Seal with failing Wrap: %v", err)
	}
	sealed := seal(t, w, []byte("x"), h)
	_, _, err = sealstream.Open(t.Context(), bytes.NewReader(sealed), failing{w, nil, errBoom}, h)
	if !errors.Is(err, errBoom) || errors.Is(err, sealstream.ErrInvalid) {
		t.Errorf("Open with unreachable key service: %v", err)
	}
	_, _, err = sealstream.Open(t.Context(), bytes.NewReader(sealed), failing{w, nil, keyring.ErrDecrypt}, h)
	if !errors.Is(err, sealstream.ErrInvalid) {
		t.Errorf("Open with ErrDecrypt: %v", err)
	}
	// A wrapper that returns a key of the wrong size.
	_, _, err = sealstream.Open(t.Context(), bytes.NewReader(sealed), shortKey{w}, h)
	if !errors.Is(err, sealstream.ErrInvalid) {
		t.Errorf("Open with a short data key: %v", err)
	}
}

type shortKey struct{ keyring.KeyWrapper }

func (shortKey) Unwrap(context.Context, []byte, []byte) ([]byte, error) { return []byte{1, 2}, nil }

func TestSealInputs(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	tests := []struct {
		name string
		h    sealstream.Header
		opts []sealstream.SealOption
		src  io.Reader
		dst  io.Writer
		want error
	}{
		{"no kind", sealstream.Header{ID: "i"}, nil, strings.NewReader(""), io.Discard, sealstream.ErrInvalidHeader},
		{"no id", sealstream.Header{Kind: "k"}, nil, strings.NewReader(""), io.Discard, sealstream.ErrInvalidHeader},
		{"bad magic", sealstream.Header{Magic: "x", Kind: "k", ID: "i"}, nil, strings.NewReader(""), io.Discard, sealstream.ErrInvalidHeader},
		{"header too large", sealstream.Header{Kind: strings.Repeat("k", 5000), ID: "i"}, nil, strings.NewReader(""), io.Discard, sealstream.ErrInvalidHeader},
		{"nil rand", sealstream.Header{Kind: "k", ID: "i"}, []sealstream.SealOption{sealstream.WithRand(nil)}, strings.NewReader(""), io.Discard, sealstream.ErrInvalidOption},
		{"short rand", sealstream.Header{Kind: "k", ID: "i"}, []sealstream.SealOption{sealstream.WithRand(strings.NewReader("abc"))}, strings.NewReader(""), io.Discard, io.ErrUnexpectedEOF},
		{"source fails", sealstream.Header{Kind: "k", ID: "i"}, nil, iotestErr{}, io.Discard, errBoom},
		{"sink fails", sealstream.Header{Kind: "k", ID: "i"}, nil, strings.NewReader("x"), iotestErr{}, errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := sealstream.Seal(t.Context(), tt.dst, tt.src, w, tt.h, tt.opts...)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

type iotestErr struct{}

func (iotestErr) Read([]byte) (int, error)  { return 0, errBoom }
func (iotestErr) Write([]byte) (int, error) { return 0, errBoom }

func TestSealCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := sealstream.Seal(ctx, io.Discard, strings.NewReader("x"), newWrapper(t), sealstream.Header{Kind: "k", ID: "i"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestSealDeterministicWithRand(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	h := sealstream.Header{Kind: "k", ID: "i"}
	mk := func() []byte {
		var b bytes.Buffer
		rnd := bytes.NewReader(bytes.Repeat([]byte{7}, 48))
		if err := sealstream.Seal(t.Context(), &b, strings.NewReader("same"), w, h, sealstream.WithRand(rnd)); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	// The wrapper adds its own random nonce, so only the salt and the key are fixed:
	// the streams differ in the wrapped key but both open.
	a, b := mk(), mk()
	for _, s := range [][]byte{a, b} {
		if got, err := open(t, w, s, h); err != nil || string(got) != "same" {
			t.Fatalf("open = %q, %v", got, err)
		}
	}
}

func TestReadAfterError(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	sealed := seal(t, w, randBytes(2*frameMax), sealstream.Header{Kind: "k", ID: "i"})
	r, _, err := sealstream.Open(t.Context(), bytes.NewReader(sealed[:len(sealed)-10]), w, sealstream.Header{})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := r.Read(nil); n != 0 || err != nil {
		t.Errorf("empty read = %d, %v", n, err)
	}
	_, first := io.ReadAll(r)
	_, second := r.Read(make([]byte, 1))
	if !errors.Is(first, sealstream.ErrTruncated) || second == nil || first.Error() != second.Error() {
		t.Errorf("errors are not sticky: %v then %v", first, second)
	}
}

// TestSmallReads reads one byte at a time across frame boundaries.
func TestSmallReads(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	data := randBytes(frameMax + 5)
	r, _, err := sealstream.Open(t.Context(), bytes.NewReader(seal(t, w, data, sealstream.Header{Kind: "k", ID: "i"})), w, sealstream.Header{})
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	one := make([]byte, 1)
	for {
		n, err := r.Read(one)
		got = append(got, one[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(got, data) {
		t.Error("data differs")
	}
}

// spacemanWrapper reimplements the key wrapper of the program the SMBAK1
// format comes from: the wrapped key is the 12-byte nonce followed by the
// AES-256-GCM ciphertext, and the ID is the first 8 bytes of
// SHA-256("spaceman-kek-id" || KEK) in hex. It is the only wrapper that
// opens streams written by that program; keyring.LocalWrapper adds a format byte.
type spacemanWrapper struct {
	id   string
	aead cipher.AEAD
}

func newSpacemanWrapper(tb testing.TB, kek []byte) spacemanWrapper {
	tb.Helper()
	block, err := aes.NewCipher(kek)
	if err != nil {
		tb.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		tb.Fatal(err)
	}
	sum := sha256.Sum256(append([]byte("spaceman-kek-id"), kek...))
	return spacemanWrapper{id: hex.EncodeToString(sum[:8]), aead: aead}
}

func (w spacemanWrapper) ID() string { return w.id }

func (w spacemanWrapper) Wrap(_ context.Context, key, aad []byte) ([]byte, error) {
	nonce := randBytes(w.aead.NonceSize())
	return w.aead.Seal(nonce, nonce, key, aad), nil
}

func (w spacemanWrapper) Unwrap(_ context.Context, wrapped, aad []byte) ([]byte, error) {
	ns := w.aead.NonceSize()
	if len(wrapped) < ns+w.aead.Overhead() {
		return nil, keyring.ErrMalformed
	}
	pt, err := w.aead.Open(nil, wrapped[:ns], wrapped[ns:], aad)
	if err != nil {
		return nil, keyring.ErrDecrypt
	}
	return pt, nil
}

// testKEK is the documented test key of the compatibility vectors: the bytes 0x00 to 0x1f.
func testKEK() []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = byte(i)
	}
	return k
}

// Vectors written by go-spaceman (internal/backup, commit f597e3b) with the
// KEK bytes 00 01 02 ... 1f. They are random in their salt, data key and
// wrap nonce; they are fixed here so every release must keep opening them.
var vectors = []struct {
	name    string
	hex     string
	kind    string
	id      string
	payload string
}{
	{
		name: "manifest",
		hex: "" +
			"534d42414b310a00000000e57b2276223a312c226b696e64223a226d616e6966657374222c226261636b75705f696422" +
			"3a22626b705f3030303030303030303030303030303030303030303030303031222c226b656b5f6964223a2232346432" +
			"393161623530323463396237222c2273616c74223a22484a5571766d644e6c5243766b6c6a564d6345736f513d3d222c" +
			"22777261707065645f64656b223a226c78706a464b6e307073724d6f556f7467706b4e673341764d45455474392b444f" +
			"616e6f70676958557156565173697058522f665979356b4c6e3670474a77545572536c636b716e7641573354314c6222" +
			"7d0000003508d1772e4b246db07716ec1cc25c3da9cf60f7fa518d1bd8a5d42cfc89a678a3f980bd45a0bf70b9610c48" +
			"e5f9a2068c7ff9726599",
		kind:    "manifest",
		id:      id1,
		payload: "go-x sealstream compatibility vector\n",
	},
	{
		name: "empty file",
		hex: "" +
			"534d42414b310a00000000f07b2276223a312c226b696e64223a2266696c653a64622f6d61696e2e73716c697465222c" +
			"226261636b75705f6964223a22626b705f3030303030303030303030303030303030303030303030303031222c226b65" +
			"6b5f6964223a2232346432393161623530323463396237222c2273616c74223a22736e557a662f52767334716d77336e" +
			"50754a504d76773d3d222c22777261707065645f64656b223a226f663662677a76532f2b7762526f676c4c33646e7175" +
			"4b4c4f4a4148384c504450544d544167714a51424d3441757534485763397a6565527662465573506756733567656a5a" +
			"626c6c35393674316637227d000000100fe9e86c5a45915980a64daddf768788",
		kind:    "file:db/main.sqlite",
		id:      id1,
		payload: "",
	},
}

func TestGoSpacemanVectors(t *testing.T) {
	t.Parallel()
	w := newSpacemanWrapper(t, testKEK())
	for _, v := range vectors {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			sealed, err := hex.DecodeString(v.hex)
			if err != nil {
				t.Fatal(err)
			}
			r, info, err := sealstream.Open(t.Context(), bytes.NewReader(sealed), w, sealstream.Header{Magic: sealstream.MagicSMBAK1, Kind: v.kind, ID: v.id})
			if err != nil {
				t.Fatal(err)
			}
			if info.Kind != v.kind || info.ID != v.id || info.KEKID != "24d291ab5024c9b7" {
				t.Errorf("info = %+v", info)
			}
			got, err := io.ReadAll(r)
			if err != nil || string(got) != v.payload {
				t.Fatalf("payload = %q, %v", got, err)
			}
			// And flipping any bit of the vector must break it.
			sealed[len(sealed)-1] ^= 1
			if _, err := open(t, w, sealed, sealstream.Header{}); err == nil {
				t.Error("a modified vector opened")
			}
		})
	}
}

// TestSealedStreamOpensWithGoSpacemanWrapper checks the other direction of
// the wrapper contract: a stream sealed with that wrapper opens with it.
func TestSealedStreamOpensWithGoSpacemanWrapper(t *testing.T) {
	t.Parallel()
	w := newSpacemanWrapper(t, testKEK())
	h := sealstream.Header{Kind: "k", ID: "i"}
	data := randBytes(frameMax + 1)
	got, err := open(t, w, seal(t, w, data, h), h)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("round trip: %v", err)
	}
}

// referenceSeal builds a stream straight from the byte-by-byte description
// in docs/format.md, without using the package, to check that the
// package reads what the description says and that multi-frame streams
// (which the vectors above do not cover) are laid out as documented.
func referenceSeal(tb testing.TB, w keyring.KeyWrapper, data []byte, kind, id string) []byte {
	tb.Helper()
	dek, salt := randBytes(32), randBytes(16)
	wrapped, err := w.Wrap(tb.Context(), dek, []byte("spaceman/bak/dek/v1|"+kind+"|"+id))
	if err != nil {
		tb.Fatal(err)
	}
	header, err := json.Marshal(map[string]any{"v": 1, "kind": kind, "backup_id": id, "kek_id": w.ID(), "salt": salt, "wrapped_dek": wrapped})
	if err != nil {
		tb.Fatal(err)
	}
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(header)))
	hash := sha256.New()
	hash.Write([]byte(sealstream.MagicSMBAK1))
	hash.Write(l[:])
	hash.Write(header)
	aad := hash.Sum(nil)
	key, err := hkdf.Key(sha256.New, dek, salt, "spaceman/bak/payload/v1", 32)
	if err != nil {
		tb.Fatal(err)
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		tb.Fatal(err)
	}
	out := append([]byte(sealstream.MagicSMBAK1), l[:]...)
	out = append(out, header...)
	for i := 0; ; i++ {
		n := min(len(data), frameMax)
		final := n == len(data) // the last frame is the one that takes the rest, a full one included
		var nonce [12]byte
		binary.BigEndian.PutUint64(nonce[3:], uint64(i))
		if final {
			nonce[11] = 1
		}
		ct := aead.Seal(nil, nonce[:], data[:n], aad) //nolint:gosec // G407: a fixed counter nonce is the format; the key is fresh per stream
		binary.BigEndian.PutUint32(l[:], uint32(len(ct)))
		out = append(append(out, l[:]...), ct...)
		data = data[n:]
		if final {
			return out
		}
	}
}

func TestReferenceStreams(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	for _, n := range []int{0, 5, frameMax, frameMax + 1, 2 * frameMax, 2*frameMax + 9} {
		t.Run(itoa(n), func(t *testing.T) {
			t.Parallel()
			data := randBytes(n)
			ref := referenceSeal(t, w, data, "file:a", id1)
			got, err := open(t, w, ref, sealstream.Header{Kind: "file:a", ID: id1})
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("reference stream: %v", err)
			}
			// The package writes streams of the same length and structure.
			own := seal(t, w, data, sealstream.Header{Kind: "file:a", ID: id1})
			if len(own) != len(ref) {
				t.Errorf("length %d, reference %d", len(own), len(ref))
			}
		})
	}
}

// errAfter reads from r and then fails with err instead of ending.
type errAfter struct {
	r   io.Reader
	err error
}

func (e errAfter) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if errors.Is(err, io.EOF) {
		return n, e.err
	}
	return n, err
}

func TestSealRejectsInvalidUTF8(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	for _, h := range []sealstream.Header{
		{Kind: "file:caf\xe9.txt", ID: id1},
		{Kind: kindDB, ID: "bkp_\xff"},
	} {
		var b bytes.Buffer
		err := sealstream.Seal(t.Context(), &b, strings.NewReader("x"), w, h)
		if !errors.Is(err, sealstream.ErrInvalidHeader) || b.Len() != 0 {
			t.Errorf("%q: err = %v, wrote %d bytes", h.Kind, err, b.Len())
		}
	}
}

func TestSourceErrorsAreNotTruncation(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	h := sealstream.Header{Kind: kindDB, ID: id1}
	sealed := seal(t, w, randBytes(3*frameMax+5), h)
	start := headerEnd(sealed)
	frame := 4 + frameMax + tagSize
	cuts := map[string]int{
		"in magic":        3,
		"in header":       magicLen + 4 + 10,
		"in frame length": start + frame + 2,
		"in frame":        start + frame + 100,
		"between frames":  start + 2*frame,
	}
	for name, cut := range cuts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := errAfter{bytes.NewReader(sealed[:cut]), errBoom}
			r, _, err := sealstream.Open(t.Context(), src, w, h)
			if err == nil {
				_, err = io.ReadAll(r)
			}
			if !errors.Is(err, errBoom) || errors.Is(err, sealstream.ErrInvalid) || errors.Is(err, sealstream.ErrTruncated) {
				t.Fatalf("err = %v, want the source error only", err)
			}
		})
	}
	t.Run("after the final frame", func(t *testing.T) {
		t.Parallel()
		r, _, err := sealstream.Open(t.Context(), errAfter{bytes.NewReader(sealed), errBoom}, w, h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(r); !errors.Is(err, errBoom) {
			t.Fatalf("err = %v, want the source error", err)
		}
	})
}

func TestNoPlaintextFromBadFrame(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	h := sealstream.Header{Kind: kindDB, ID: id1}
	data := randBytes(3 * frameMax)
	sealed := seal(t, w, data, h)
	sealed[headerEnd(sealed)+4+frameMax+tagSize+4+100] ^= 1 // frame 1
	r, _, err := sealstream.Open(t.Context(), bytes.NewReader(sealed), w, h)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if !errors.Is(err, sealstream.ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
	if !bytes.Equal(got, data[:frameMax]) {
		t.Fatalf("got %d bytes before the error, want exactly frame 0 (%d)", len(got), frameMax)
	}
}

func TestOpenWrongKeyIDQuoted(t *testing.T) {
	t.Parallel()
	w := newWrapper(t)
	h := sealstream.Header{Kind: kindDB, ID: id1}
	_, _, err := sealstream.Open(t.Context(), bytes.NewReader(seal(t, w, []byte("x"), h)), fixedID{w, "a\x1b[31mb"}, h)
	if !errors.Is(err, sealstream.ErrWrongKey) || strings.ContainsRune(err.Error(), 0x1b) {
		t.Fatalf("err = %q", err)
	}
}

// cancelReader cancels a context once its first Read has been served.
type cancelReader struct {
	r      io.Reader
	cancel context.CancelFunc
}

func (c cancelReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.cancel()
	return n, err
}

func TestSealCanceledMidStream(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	src := cancelReader{bytes.NewReader(randBytes(4 * frameMax)), cancel}
	err := sealstream.Seal(ctx, io.Discard, src, newWrapper(t), sealstream.Header{Kind: "k", ID: "i"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
