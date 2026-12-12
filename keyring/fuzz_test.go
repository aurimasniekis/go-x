package keyring_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/keyring"
)

// FuzzOpen feeds arbitrary bytes to Open: it must never panic, and must
// fail with one of the documented errors unless the input is a value it
// sealed.
func FuzzOpen(f *testing.F) {
	kr, _ := newKeyring(f)
	sealed, _ := kr.Seal("field", []byte("aad"), []byte("value"))
	f.Add(sealed, []byte("aad"))
	f.Add([]byte{}, []byte{})
	f.Add(append([]byte{1, 0, 0, 0, 1}, make([]byte, 28)...), []byte("aad"))
	f.Add(append([]byte{1, 0, 0, 0, 0}, make([]byte, 28)...), []byte(nil))
	f.Fuzz(func(t *testing.T, in, aad []byte) {
		pt, err := kr.Open("field", aad, in)
		if err == nil {
			// Each fuzzing worker has its own keys, so only its own seed
			// can open.
			if len(in) != len(sealed) || !bytes.Equal(aad, []byte("aad")) || string(pt) != "value" {
				t.Fatalf("Open accepted a forged value: %x", in)
			}
			return
		}
		if !errors.Is(err, keyring.ErrMalformed) && !errors.Is(err, keyring.ErrUnknownVersion) && !errors.Is(err, keyring.ErrDecrypt) {
			t.Fatalf("Open: undocumented error %v", err)
		}
		if v, verr := keyring.SealedVersion(in); verr == nil && v == 0 {
			t.Fatal("SealedVersion accepted version 0")
		}
	})
}

// FuzzSealOpen checks the round trip for arbitrary plaintext and aad.
func FuzzSealOpen(f *testing.F) {
	kr, _ := newKeyring(f)
	f.Add([]byte("value"), []byte("aad"))
	f.Add([]byte{}, []byte{})
	f.Fuzz(func(t *testing.T, pt, aad []byte) {
		sealed, err := kr.Seal("field", aad, pt)
		if err != nil {
			t.Fatal(err)
		}
		got, err := kr.Open("field", aad, sealed)
		if err != nil || !bytes.Equal(got, pt) {
			t.Fatalf("round trip = %x, %v", got, err)
		}
		if _, err := kr.Open("field", append(bytes.Clone(aad), 0), sealed); !errors.Is(err, keyring.ErrDecrypt) {
			t.Fatalf("Open with longer aad: %v", err)
		}
	})
}

// FuzzVerifyMAC feeds arbitrary tags to VerifyMAC and TagVersion.
func FuzzVerifyMAC(f *testing.F) {
	kr, _ := newKeyring(f)
	tag, _ := kr.MAC("token", []byte("data"))
	f.Add([]byte("data"), tag)
	f.Add([]byte{}, []byte{})
	f.Fuzz(func(t *testing.T, data, tag []byte) {
		ok := kr.VerifyMAC("token", data, tag)
		want, _ := kr.MAC("token", data)
		if ok != bytes.Equal(tag, want) {
			t.Fatalf("VerifyMAC = %v for tag %x", ok, tag)
		}
		if _, err := keyring.TagVersion(tag); err != nil && !errors.Is(err, keyring.ErrMalformed) {
			t.Fatalf("TagVersion: %v", err)
		}
	})
}

// FuzzParseKEK checks that ParseKEK returns 32 nonzero bytes or
// ErrInvalidKEK, and never echoes its input.
func FuzzParseKEK(f *testing.F) {
	f.Add(keyring.EncodeKEK(kek(1)))
	f.Add("")
	f.Add("  AAAA  ")
	f.Fuzz(func(t *testing.T, s string) {
		k, err := keyring.ParseKEK(s)
		if err != nil {
			if !errors.Is(err, keyring.ErrInvalidKEK) {
				t.Fatalf("ParseKEK: %v", err)
			}
			if len(s) > 8 && bytes.Contains([]byte(err.Error()), []byte(s)) {
				t.Fatalf("error echoes the input: %v", err)
			}
			return
		}
		if len(k) != keyring.KEKSize || bytes.Equal(k, make([]byte, keyring.KEKSize)) {
			t.Fatalf("ParseKEK = %x", k)
		}
	})
}

// FuzzUnwrap feeds arbitrary wrapped keys to LocalWrapper.Unwrap.
func FuzzUnwrap(f *testing.F) {
	w := wrapper(f, 1)
	wrapped, _ := w.Wrap(f.Context(), kek(7), []byte("aad"))
	f.Add(wrapped)
	f.Add([]byte{1})
	f.Fuzz(func(t *testing.T, in []byte) {
		k, err := w.Unwrap(t.Context(), in, []byte("aad"))
		// The fuzzing workers wrap their own seed with a fresh nonce, so
		// any value that unwraps must hold the seed's key.
		switch {
		case err == nil && (len(in) != len(wrapped) || !bytes.Equal(k, kek(7))):
			t.Fatalf("Unwrap accepted a forged value: %x", in)
		case err != nil && !errors.Is(err, keyring.ErrMalformed) && !errors.Is(err, keyring.ErrDecrypt):
			t.Fatalf("Unwrap: undocumented error %v", err)
		}
	})
}
