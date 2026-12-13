package keyring_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/keyring"
)

func TestNewLocalWrapper(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		kek  []byte
		want error
	}{
		{"ok", kek(1), nil},
		{"short", kek(1)[:31], keyring.ErrInvalidKEK},
		{"long", append(kek(1), 1), keyring.ErrInvalidKEK},
		{"empty", nil, keyring.ErrInvalidKEK},
		{"all zero", make([]byte, keyring.KEKSize), keyring.ErrInvalidKEK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w, err := keyring.NewLocalWrapper(tt.kek)
			if !errors.Is(err, tt.want) || (err == nil) != (w != nil) {
				t.Errorf("NewLocalWrapper: %v, %v; want %v", w, err, tt.want)
			}
		})
	}
}

func TestLocalWrapperID(t *testing.T) {
	t.Parallel()
	a, b := wrapper(t, 1), wrapper(t, 2)
	if a.ID() != wrapper(t, 1).ID() {
		t.Error("ID differs for the same KEK")
	}
	if a.ID() == b.ID() {
		t.Error("ID is the same for two KEKs")
	}
	if !strings.HasPrefix(a.ID(), "local:") || len(a.ID()) != len("local:")+16 {
		t.Errorf("ID = %q, want local: and 16 hex digits", a.ID())
	}
	k := kek(0xab)
	if w, _ := keyring.NewLocalWrapper(k); strings.Contains(w.ID(), "abab") {
		t.Errorf("ID %q shows key bytes", w.ID())
	}
}

func TestLocalWrapperWrap(t *testing.T) {
	t.Parallel()
	w := wrapper(t, 1)
	ctx := t.Context()
	key := bytes.Repeat([]byte{0x42}, 32)
	wrapped, err := w.Wrap(ctx, key, []byte("aad"))
	if err != nil {
		t.Fatal(err)
	}
	if len(wrapped) != 61 || bytes.Contains(wrapped, key[:8]) {
		t.Errorf("wrapped = %d bytes, want 61 without the key", len(wrapped))
	}
	if got, err := w.Unwrap(ctx, wrapped, []byte("aad")); err != nil || !bytes.Equal(got, key) {
		t.Errorf("Unwrap = %x, %v", got, err)
	}
	flipped := bytes.Clone(wrapped)
	flipped[30] ^= 1
	tests := []struct {
		name    string
		w       *keyring.LocalWrapper
		wrapped []byte
		aad     []byte
		want    error
	}{
		{"other aad", w, wrapped, []byte("other"), keyring.ErrDecrypt},
		{"other KEK", wrapper(t, 2), wrapped, []byte("aad"), keyring.ErrDecrypt},
		{"flipped", w, flipped, []byte("aad"), keyring.ErrDecrypt},
		{"short", w, wrapped[:28], []byte("aad"), keyring.ErrMalformed},
		{"format", w, append([]byte{9}, wrapped[1:]...), []byte("aad"), keyring.ErrMalformed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got, err := tt.w.Unwrap(ctx, tt.wrapped, tt.aad); !errors.Is(err, tt.want) || got != nil {
				t.Errorf("Unwrap = %x, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestParseKEK(t *testing.T) {
	t.Parallel()
	k := make([]byte, keyring.KEKSize)
	for i := range k {
		k[i] = byte(0xf0 + i) // includes bytes that encode to + and / in base64
	}
	tests := []struct {
		name string
		in   string
		want error
	}{
		{"std", base64.StdEncoding.EncodeToString(k), nil},
		{"raw std", base64.RawStdEncoding.EncodeToString(k), nil},
		{"url", base64.URLEncoding.EncodeToString(k), nil},
		{"raw url", base64.RawURLEncoding.EncodeToString(k), nil},
		{"newline", keyring.EncodeKEK(k) + "\n", nil},
		{"spaces", "  " + keyring.EncodeKEK(k) + " \t", nil},
		{"empty", "", keyring.ErrInvalidKEK},
		{"short", base64.StdEncoding.EncodeToString(k[:31]), keyring.ErrInvalidKEK},
		{"long", base64.StdEncoding.EncodeToString(slices.Concat(k, []byte{1})), keyring.ErrInvalidKEK},
		{"not base64", strings.Repeat("!", 44), keyring.ErrInvalidKEK},
		{"hex", strings.Repeat("ab", 32), keyring.ErrInvalidKEK},
		{"all zero", base64.StdEncoding.EncodeToString(make([]byte, 32)), keyring.ErrInvalidKEK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := keyring.ParseKEK(tt.in)
			if !errors.Is(err, tt.want) {
				t.Fatalf("ParseKEK: err = %v, want %v", err, tt.want)
			}
			if err == nil && !bytes.Equal(got, k) {
				t.Errorf("ParseKEK = %x, want %x", got, k)
			}
			if err != nil && len(tt.in) > 4 && strings.Contains(err.Error(), strings.TrimSpace(tt.in)) {
				t.Errorf("error %q contains the input", err)
			}
		})
	}
}

func TestGenerateKEK(t *testing.T) {
	t.Parallel()
	a, b := keyring.GenerateKEK(), keyring.GenerateKEK()
	if len(a) != keyring.KEKSize || bytes.Equal(a, b) {
		t.Errorf("GenerateKEK = %d bytes, equal twice: %v", len(a), bytes.Equal(a, b))
	}
	got, err := keyring.ParseKEK(keyring.EncodeKEK(a))
	if err != nil || !bytes.Equal(got, a) {
		t.Errorf("ParseKEK(EncodeKEK(k)) = %v", err)
	}
	if _, err := keyring.NewLocalWrapper(a); err != nil {
		t.Errorf("NewLocalWrapper(GenerateKEK()): %v", err)
	}
}

func TestFormatVersions(t *testing.T) {
	t.Parallel()
	tag := append([]byte{1, 0, 0, 1, 2}, make([]byte, 32)...)
	if v, err := keyring.TagVersion(tag); err != nil || v != 258 {
		t.Errorf("TagVersion = %d, %v; want 258", v, err)
	}
	for name, b := range map[string][]byte{
		"short":     tag[:36],
		"long":      append(bytes.Clone(tag), 0),
		"format":    append([]byte{2}, tag[1:]...),
		"version 0": append([]byte{1, 0, 0, 0, 0}, tag[5:]...),
	} {
		if _, err := keyring.TagVersion(b); !errors.Is(err, keyring.ErrMalformed) {
			t.Errorf("TagVersion(%s): err = %v, want ErrMalformed", name, err)
		}
	}
}
