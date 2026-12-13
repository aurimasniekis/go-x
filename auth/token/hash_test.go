package token_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/token"
)

const raw1 = "acme_at_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func key(v uint8, b byte) token.HMACKey {
	return token.HMACKey{Version: v, Secret: bytes.Repeat([]byte{b}, token.MinKeyLen)}
}

func TestSHA256(t *testing.T) {
	t.Parallel()
	h := token.NewSHA256("acme_at_")
	d1, err := h.Digest(raw1)
	if err != nil || len(d1) != 32 {
		t.Fatalf("Digest = %x, %v", d1, err)
	}
	d2, _ := h.Digest(raw1)
	if !bytes.Equal(d1, d2) {
		t.Error("Digest is not deterministic")
	}
	all, err := h.Digests(raw1)
	if err != nil || len(all) != 1 || !bytes.Equal(all[0], d1) {
		t.Errorf("Digests = %x, %v", all, err)
	}
	other, _ := token.NewSHA256("acme_rt_").Digest(raw1)
	if bytes.Equal(other, d1) {
		t.Error("different domains give the same digest")
	}
	// Length-prefixing keeps ("ab", "c...") and ("a", "bc...") apart.
	x, _ := token.NewSHA256("ab").Digest("c")
	y, _ := token.NewSHA256("a").Digest("bc")
	if bytes.Equal(x, y) {
		t.Error("domain and token are not separated")
	}
	var zero token.SHA256Hasher
	if d, err := zero.Digest(raw1); err != nil || len(d) != 32 {
		t.Errorf("zero SHA256Hasher: %x, %v", d, err)
	}
}

func TestHMACHasherRedacted(t *testing.T) {
	t.Parallel()
	secret := bytes.Repeat([]byte{0x5a}, token.MinKeyLen)
	h, err := token.NewHMAC("d", token.HMACKey{Version: 1, Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	k := token.HMACKey{Version: 1, Secret: secret}
	var buf bytes.Buffer
	lg := slog.New(slog.NewTextHandler(&buf, nil))
	lg.Info("x", "h", h, "k", k)
	bad := []string{fmt.Sprint(secret), hex.EncodeToString(secret), "Secret:["}
	for _, out := range []string{fmt.Sprintf("%v %+v %#v %s", h, h, h, h), fmt.Sprintf("%v %+v %#v", k, k, k), buf.String()} {
		for _, b := range bad {
			if strings.Contains(out, b) {
				t.Errorf("output %q leaks key material (%q)", out, b)
			}
		}
	}
}

func TestHintBits(t *testing.T) {
	t.Parallel()
	if got := token.Hint(raw1); got != raw1[len(raw1)-token.HintLen:] {
		t.Errorf("Hint = %q", got)
	}
}

func TestNewHMACErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		keys []token.HMACKey
	}{
		{"no keys", nil},
		{"version 0", []token.HMACKey{key(0, 1)}},
		{"short secret", []token.HMACKey{{Version: 1, Secret: make([]byte, token.MinKeyLen-1)}}},
		{"repeated version", []token.HMACKey{key(1, 1), key(2, 2), key(1, 3)}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := token.NewHMAC("d", c.keys...); !errors.Is(err, token.ErrInvalidKey) {
				t.Errorf("NewHMAC = %v, want ErrInvalidKey", err)
			}
		})
	}
}

func TestHMACRotation(t *testing.T) {
	t.Parallel()
	old, err := token.NewHMAC("acme_at_", key(1, 0x11))
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := token.NewHMAC("acme_at_", key(2, 0x22), key(1, 0x11))
	if err != nil {
		t.Fatal(err)
	}
	dOld, _ := old.Digest(raw1)
	if len(dOld) != 33 || dOld[0] != 1 {
		t.Fatalf("Digest = %x, want version byte 1 and 32 bytes of MAC", dOld)
	}
	dNew, _ := rotated.Digest(raw1)
	if dNew[0] != 2 {
		t.Errorf("rotated Digest version = %d, want 2", dNew[0])
	}
	all, err := rotated.Digests(raw1)
	if err != nil || len(all) != 2 {
		t.Fatalf("Digests = %x, %v", all, err)
	}
	if !bytes.Equal(all[0], dNew) || !bytes.Equal(all[1], dOld) {
		t.Error("Digests does not list the current key first and still find the old digest")
	}
	plain, _ := token.NewSHA256("acme_at_").Digest(raw1)
	if bytes.Equal(plain, dOld[1:]) {
		t.Error("HMAC digest equals the unkeyed digest")
	}
}

func TestHMACCopiesSecret(t *testing.T) {
	t.Parallel()
	k := key(1, 0x11)
	h, err := token.NewHMAC("d", k)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := h.Digest(raw1)
	k.Secret[0] ^= 0xff
	after, _ := h.Digest(raw1)
	if !bytes.Equal(before, after) {
		t.Error("changing the caller's secret changed the hasher")
	}
}

func TestZeroHMAC(t *testing.T) {
	t.Parallel()
	var h token.HMACHasher
	if _, err := h.Digest(raw1); !errors.Is(err, token.ErrInvalidKey) {
		t.Errorf("Digest = %v, want ErrInvalidKey", err)
	}
	if _, err := h.Digests(raw1); !errors.Is(err, token.ErrInvalidKey) {
		t.Errorf("Digests = %v, want ErrInvalidKey", err)
	}
}
