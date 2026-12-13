package keyring_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/keyring"
)

// kek returns a fixed test key-encryption key filled with b.
func kek(b byte) []byte { return bytes.Repeat([]byte{b}, keyring.KEKSize) }

// wrapper returns a LocalWrapper for kek(b).
func wrapper(tb testing.TB, b byte) *keyring.LocalWrapper {
	tb.Helper()
	w, err := keyring.NewLocalWrapper(kek(b))
	if err != nil {
		tb.Fatalf("NewLocalWrapper: %v", err)
	}
	return w
}

// load loads a keyring over st with wrapper(1) and purposes.
func load(tb testing.TB, st keyring.KeyStore, purposes ...keyring.Purpose) *keyring.Keyring {
	tb.Helper()
	kr, err := keyring.Load(tb.Context(), st, wrapper(tb, 1), purposes)
	if err != nil {
		tb.Fatalf("Load: %v", err)
	}
	return kr
}

// newKeyring returns a keyring with purposes "field" and "token" over a
// new MemoryStore.
func newKeyring(tb testing.TB) (*keyring.Keyring, *keyring.MemoryStore) {
	tb.Helper()
	st := keyring.NewMemoryStore()
	return load(tb, st, "field", "token"), st
}

// seal seals pt for p, failing the test on error.
func seal(tb testing.TB, kr *keyring.Keyring, p keyring.Purpose, aad, pt []byte) []byte {
	tb.Helper()
	s, err := kr.Seal(p, aad, pt)
	if err != nil {
		tb.Fatalf("Seal: %v", err)
	}
	return s
}

func TestSealOpen(t *testing.T) {
	t.Parallel()
	kr, _ := newKeyring(t)
	aad := keyring.AAD("users", "totp_secret", "user-1")
	tests := []struct {
		name      string
		plaintext []byte
		aad       []byte
	}{
		{"empty", nil, aad},
		{"short", []byte("x"), aad},
		{"no aad", []byte("secret value"), nil},
		{"large", bytes.Repeat([]byte("0123456789"), 10000), aad},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sealed := seal(t, kr, "field", tt.aad, tt.plaintext)
			if len(sealed) != len(tt.plaintext)+keyring.SealOverhead {
				t.Errorf("len(sealed) = %d, want %d", len(sealed), len(tt.plaintext)+keyring.SealOverhead)
			}
			if v, err := keyring.SealedVersion(sealed); err != nil || v != 1 {
				t.Errorf("SealedVersion = %d, %v; want 1", v, err)
			}
			if len(tt.plaintext) >= 8 && bytes.Contains(sealed, tt.plaintext) {
				t.Error("sealed value contains the plaintext")
			}
			got, err := kr.Open("field", tt.aad, sealed)
			if err != nil || !bytes.Equal(got, tt.plaintext) {
				t.Errorf("Open = %q, %v; want the plaintext", got, err)
			}
			again := seal(t, kr, "field", tt.aad, tt.plaintext)
			if bytes.Equal(again, sealed) {
				t.Error("two seals of the same value are equal: nonce reused")
			}
		})
	}
}

func TestOpenErrors(t *testing.T) {
	t.Parallel()
	kr, _ := newKeyring(t)
	aad := keyring.AAD("users", "secret", "user-1")
	sealed := seal(t, kr, "field", aad, []byte("s3cr3t-plain"))
	flip := func(i int) []byte {
		b := slices.Clone(sealed)
		b[i] ^= 0x01
		return b
	}
	withVersion := func(v byte) []byte {
		b := slices.Clone(sealed)
		b[4] = v
		return b
	}
	tests := []struct {
		name    string
		purpose keyring.Purpose
		aad     []byte
		sealed  []byte
		want    error
	}{
		{"other aad", "field", keyring.AAD("users", "secret", "user-2"), sealed, keyring.ErrDecrypt},
		{"no aad", "field", nil, sealed, keyring.ErrDecrypt},
		{"other purpose", "token", aad, sealed, keyring.ErrDecrypt},
		{"flipped nonce", "field", aad, flip(5), keyring.ErrDecrypt},
		{"flipped ciphertext", "field", aad, flip(len(sealed) - 20), keyring.ErrDecrypt},
		{"flipped tag", "field", aad, flip(len(sealed) - 1), keyring.ErrDecrypt},
		{"truncated", "field", aad, sealed[:len(sealed)-1], keyring.ErrDecrypt},
		{"too short", "field", aad, sealed[:keyring.SealOverhead-1], keyring.ErrMalformed},
		{"empty", "field", aad, nil, keyring.ErrMalformed},
		{"format", "field", aad, flip(0), keyring.ErrMalformed},
		{"version 0", "field", aad, withVersion(0), keyring.ErrMalformed},
		{"unknown version", "field", aad, withVersion(9), keyring.ErrUnknownVersion},
		{"unknown purpose", "missing", aad, sealed, keyring.ErrUnknownPurpose},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := kr.Open(tt.purpose, tt.aad, tt.sealed)
			if !errors.Is(err, tt.want) || got != nil {
				t.Errorf("Open = %q, %v; want %v", got, err, tt.want)
			}
			if err != nil && strings.Contains(err.Error(), "s3cr3t") {
				t.Errorf("error %q contains the plaintext", err)
			}
		})
	}
}

func TestMAC(t *testing.T) {
	t.Parallel()
	kr, _ := newKeyring(t)
	data := []byte("tok_abc")
	tag, err := kr.MAC("token", data)
	if err != nil {
		t.Fatalf("MAC: %v", err)
	}
	if len(tag) != keyring.TagSize {
		t.Errorf("len(tag) = %d, want %d", len(tag), keyring.TagSize)
	}
	if v, err := keyring.TagVersion(tag); err != nil || v != 1 {
		t.Errorf("TagVersion = %d, %v; want 1", v, err)
	}
	again, _ := kr.MAC("token", data)
	if !bytes.Equal(tag, again) {
		t.Error("MAC is not deterministic")
	}
	other, _ := kr.MAC("field", data)
	if bytes.Equal(tag[5:], other[5:]) {
		t.Error("MAC is the same for two purposes")
	}
	if !kr.VerifyMAC("token", data, tag) {
		t.Error("VerifyMAC rejects a valid tag")
	}
	bad := slices.Clone(tag)
	bad[len(bad)-1] ^= 1
	for name, c := range map[string]struct {
		p    keyring.Purpose
		data []byte
		tag  []byte
	}{
		"other data":    {"token", []byte("tok_abd"), tag},
		"other purpose": {"field", data, tag},
		"flipped":       {"token", data, bad},
		"short":         {"token", data, tag[:10]},
		"unknown":       {"missing", data, tag},
	} {
		if kr.VerifyMAC(c.p, c.data, c.tag) {
			t.Errorf("VerifyMAC accepts %s", name)
		}
	}

	v, err := kr.Rotate(t.Context(), "token")
	if err != nil || v != 2 {
		t.Fatalf("Rotate = %d, %v", v, err)
	}
	all, err := kr.MACAll("token", data)
	if err != nil || len(all) != 2 {
		t.Fatalf("MACAll = %d tags, %v; want 2", len(all), err)
	}
	if v0, _ := keyring.TagVersion(all[0]); v0 != 2 || !bytes.Equal(all[1], tag) {
		t.Errorf("MACAll = versions %v; want the active version first, then the old tag", all)
	}
	if cur, _ := kr.MAC("token", data); !bytes.Equal(cur, all[0]) {
		t.Error("MAC after Rotate differs from MACAll[0]")
	}
	if !kr.VerifyMAC("token", data, tag) {
		t.Error("VerifyMAC rejects a tag of the old version")
	}
	if err := kr.Retire(t.Context(), "token", 1); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	if kr.VerifyMAC("token", data, tag) {
		t.Error("VerifyMAC accepts a tag of a retired version")
	}
	if all, _ := kr.MACAll("token", data); len(all) != 1 {
		t.Errorf("MACAll after Retire = %d tags, want 1", len(all))
	}
}

func TestNeedsResealNewerVersion(t *testing.T) {
	t.Parallel()
	kr, st := newKeyring(t)
	other := load(t, st, "field", "token")
	if _, err := other.Rotate(t.Context(), "field"); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	newer := seal(t, other, "field", nil, []byte("value"))
	if kr.NeedsReseal("field", newer) {
		t.Error("NeedsReseal = true for a version newer than the loaded active one")
	}
	if err := kr.Reload(t.Context()); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if kr.NeedsReseal("field", newer) {
		t.Error("NeedsReseal = true for the active version after Reload")
	}
}

func TestLoadLostPurpose(t *testing.T) {
	t.Parallel()
	_, st := newKeyring(t)
	keys, err := st.Keys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.Canary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	lost := keyring.NewMemoryStore()
	for _, k := range keys {
		if k.Purpose != "token" {
			if err := lost.CreateKey(t.Context(), k); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := lost.PutCanary(t.Context(), c, ""); err != nil {
		t.Fatal(err)
	}
	_, err = keyring.Load(t.Context(), lost, wrapper(t, 1), []keyring.Purpose{"field", "token"})
	if !errors.Is(err, keyring.ErrKeysMissing) {
		t.Errorf("Load = %v, want ErrKeysMissing", err)
	}
}

func TestRotateReseal(t *testing.T) {
	t.Parallel()
	kr, _ := newKeyring(t)
	aad := keyring.AAD("t", "c", "1")
	old := seal(t, kr, "field", aad, []byte("value"))
	if kr.NeedsReseal("field", old) {
		t.Error("NeedsReseal before Rotate")
	}
	if v, err := kr.Rotate(t.Context(), "field"); err != nil || v != 2 {
		t.Fatalf("Rotate = %d, %v; want 2", v, err)
	}
	if got := kr.ActiveVersion("field"); got != 2 {
		t.Errorf("ActiveVersion = %d, want 2", got)
	}
	if got := kr.ActiveVersion("token"); got != 1 {
		t.Errorf("ActiveVersion of another purpose = %d, want 1", got)
	}
	if !kr.NeedsReseal("field", old) {
		t.Error("NeedsReseal = false for a value of the old version")
	}
	if kr.NeedsReseal("field", []byte("junk")) || kr.NeedsReseal("missing", old) {
		t.Error("NeedsReseal = true for a malformed value or unknown purpose")
	}
	fresh, err := kr.Reseal("field", aad, old)
	if err != nil {
		t.Fatalf("Reseal: %v", err)
	}
	if v, _ := keyring.SealedVersion(fresh); v != 2 || kr.NeedsReseal("field", fresh) {
		t.Errorf("resealed version = %d, want 2", v)
	}
	for _, s := range [][]byte{old, fresh} {
		if got, err := kr.Open("field", aad, s); err != nil || string(got) != "value" {
			t.Errorf("Open = %q, %v", got, err)
		}
	}
	if _, err := kr.Reseal("field", []byte("other"), old); !errors.Is(err, keyring.ErrDecrypt) {
		t.Errorf("Reseal with other aad: err = %v, want ErrDecrypt", err)
	}
	want := []keyring.PurposeStatus{
		{Purpose: "field", Active: 2, Versions: []uint32{1, 2}},
		{Purpose: "token", Active: 1, Versions: []uint32{1}},
	}
	if got := kr.Status(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Status = %v, want %v", got, want)
	}
}

func TestRetire(t *testing.T) {
	t.Parallel()
	kr, st := newKeyring(t)
	ctx := t.Context()
	aad := keyring.AAD("t", "c", "1")
	old := seal(t, kr, "field", aad, []byte("value"))
	if err := kr.Retire(ctx, "field", 1); !errors.Is(err, keyring.ErrActiveKey) {
		t.Errorf("Retire of the active version: err = %v, want ErrActiveKey", err)
	}
	if _, err := kr.Rotate(ctx, "field"); err != nil {
		t.Fatal(err)
	}
	if err := kr.Retire(ctx, "field", 7); !errors.Is(err, keyring.ErrUnknownVersion) {
		t.Errorf("Retire of a missing version: err = %v, want ErrUnknownVersion", err)
	}
	if err := kr.Retire(ctx, "missing", 1); !errors.Is(err, keyring.ErrUnknownPurpose) {
		t.Errorf("Retire of an unknown purpose: err = %v, want ErrUnknownPurpose", err)
	}
	if err := kr.Retire(ctx, "field", 1); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	if err := kr.Retire(ctx, "field", 1); !errors.Is(err, keyring.ErrUnknownVersion) {
		t.Errorf("Retire again: err = %v, want ErrUnknownVersion", err)
	}
	if _, err := kr.Open("field", aad, old); !errors.Is(err, keyring.ErrUnknownVersion) {
		t.Errorf("Open of a retired version: err = %v, want ErrUnknownVersion", err)
	}
	keys, _ := st.Keys(ctx)
	for _, k := range keys {
		if k.Purpose == "field" && k.Version == 1 && (!k.Retired() || k.Wrapped != nil) {
			t.Errorf("stored retired key: retired %v, %d wrapped bytes", k.Retired(), len(k.Wrapped))
		}
	}
	again := load(t, st, "field", "token")
	if got := again.Status()[0].Versions; !slices.Equal(got, []uint32{2}) {
		t.Errorf("versions after Load = %v, want [2]", got)
	}
	if v, err := again.Rotate(ctx, "field"); err != nil || v != 3 {
		t.Errorf("Rotate after retiring = %d, %v; want 3", v, err)
	}
}

func TestLoadPersists(t *testing.T) {
	t.Parallel()
	st := keyring.NewMemoryStore()
	first := load(t, st, "field")
	aad := keyring.AAD("x")
	sealed := seal(t, first, "field", aad, []byte("value"))
	tag, _ := first.MAC("field", []byte("data"))

	second := load(t, st, "field", "token")
	if got, err := second.Open("field", aad, sealed); err != nil || string(got) != "value" {
		t.Errorf("Open in a second keyring = %q, %v", got, err)
	}
	if !second.VerifyMAC("field", []byte("data"), tag) {
		t.Error("VerifyMAC in a second keyring rejects the tag")
	}
	third := load(t, st)
	if got := third.Status(); len(got) != 2 {
		t.Errorf("Load without purposes loads %d purposes, want the 2 stored", len(got))
	}
	if third.WrapperID() != wrapper(t, 1).ID() {
		t.Errorf("WrapperID = %q", third.WrapperID())
	}
}

func TestLoadInvalidPurpose(t *testing.T) {
	t.Parallel()
	for _, p := range []keyring.Purpose{"", "Field", "a/b", "-x", ".x", "a b", "é", keyring.Purpose(strings.Repeat("a", 65))} {
		_, err := keyring.Load(t.Context(), keyring.NewMemoryStore(), wrapper(t, 1), []keyring.Purpose{p})
		if !errors.Is(err, keyring.ErrInvalidPurpose) {
			t.Errorf("Load(%q): err = %v, want ErrInvalidPurpose", p, err)
		}
	}
	for _, p := range []keyring.Purpose{"a", "0", "totp.secret", "oidc_state-v2", keyring.Purpose(strings.Repeat("a", 64))} {
		if _, err := keyring.Load(t.Context(), keyring.NewMemoryStore(), wrapper(t, 1), []keyring.Purpose{p, p}); err != nil {
			t.Errorf("Load(%q): %v", p, err)
		}
	}
}

func TestLoadWrongWrapper(t *testing.T) {
	t.Parallel()
	st := keyring.NewMemoryStore()
	load(t, st, "field")
	wrong := wrapper(t, 2)
	_, err := keyring.Load(t.Context(), st, wrong, []keyring.Purpose{"field"})
	if !errors.Is(err, keyring.ErrWrongWrapper) {
		t.Fatalf("Load with another KEK: err = %v, want ErrWrongWrapper", err)
	}
	if strings.Contains(err.Error(), keyring.EncodeKEK(kek(2))) || strings.Contains(err.Error(), keyring.EncodeKEK(kek(1))) {
		t.Errorf("error %q contains a KEK", err)
	}

	// A wrapper with the same ID but another key: the canary does not unwrap.
	same := idWrapper{KeyWrapper: wrong, id: wrapper(t, 1).ID()}
	if _, err := keyring.Load(t.Context(), st, same, nil); !errors.Is(err, keyring.ErrWrongWrapper) {
		t.Errorf("Load with a forged wrapper ID: err = %v, want ErrWrongWrapper", err)
	}
}

// idWrapper overrides the ID of a KeyWrapper.
type idWrapper struct {
	keyring.KeyWrapper
	id string
}

func (w idWrapper) ID() string { return w.id }

// failWrapper fails Unwrap with err.
type failWrapper struct {
	keyring.KeyWrapper
	err error
}

func (w failWrapper) Unwrap(context.Context, []byte, []byte) ([]byte, error) { return nil, w.err }

// rawWrapper returns its input from Wrap and Unwrap, to plant raw keys.
type rawWrapper struct{}

func (rawWrapper) ID() string { return "raw" }

func (rawWrapper) Wrap(_ context.Context, key, _ []byte) ([]byte, error) {
	return slices.Clone(key), nil
}

func (rawWrapper) Unwrap(_ context.Context, wrapped, _ []byte) ([]byte, error) {
	return slices.Clone(wrapped), nil
}

func TestLoadStoreChecks(t *testing.T) {
	t.Parallel()
	errDown := errors.New("kms unavailable")
	w := wrapper(t, 1)
	ctx := t.Context()
	tests := []struct {
		name  string
		setup func(t *testing.T, st *keyring.MemoryStore)
		w     keyring.KeyWrapper
		want  error
	}{
		{"canary without keys", func(t *testing.T, st *keyring.MemoryStore) {
			t.Helper()
			other := keyring.NewMemoryStore()
			if _, err := keyring.Load(ctx, other, w, []keyring.Purpose{"field"}); err != nil {
				t.Fatal(err)
			}
			c, _ := other.Canary(ctx)
			if err := st.PutCanary(ctx, c, ""); err != nil {
				t.Fatal(err)
			}
		}, w, keyring.ErrKeysMissing},
		{"invalid stored purpose", func(t *testing.T, st *keyring.MemoryStore) {
			t.Helper()
			_ = st.CreateKey(ctx, keyring.Key{Purpose: "Bad", Version: 1, WrapperID: w.ID()})
		}, w, keyring.ErrMalformed},
		{"stored version 0", func(t *testing.T, st *keyring.MemoryStore) {
			t.Helper()
			_ = st.CreateKey(ctx, keyring.Key{Purpose: "field", Version: 0, WrapperID: w.ID()})
		}, w, keyring.ErrMalformed},
		{"key under another wrapper", func(t *testing.T, st *keyring.MemoryStore) {
			t.Helper()
			_ = st.CreateKey(ctx, keyring.Key{Purpose: "field", Version: 1, WrapperID: "kms:other"})
		}, w, keyring.ErrWrongWrapper},
		{"garbage wrapped key", func(t *testing.T, st *keyring.MemoryStore) {
			t.Helper()
			_ = st.CreateKey(ctx, keyring.Key{Purpose: "field", Version: 1, WrapperID: w.ID(), Wrapped: []byte("junk")})
		}, w, keyring.ErrMalformed},
		{"short data key", func(t *testing.T, st *keyring.MemoryStore) {
			t.Helper()
			_ = st.CreateKey(ctx, keyring.Key{Purpose: "field", Version: 1, WrapperID: "raw", Wrapped: []byte("short")})
		}, rawWrapper{}, keyring.ErrMalformed},
		{"no versions left", func(t *testing.T, st *keyring.MemoryStore) {
			t.Helper()
			_ = st.CreateKey(ctx, keyring.Key{Purpose: "field", Version: ^uint32(0), RetiredAt: time.Unix(1, 0)})
		}, w, keyring.ErrMalformed},
		{"unwrap fails", func(t *testing.T, st *keyring.MemoryStore) {
			t.Helper()
			load(t, st, "field")
		}, failWrapper{KeyWrapper: w, err: errDown}, errDown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := keyring.NewMemoryStore()
			tt.setup(t, st)
			_, err := keyring.Load(ctx, st, tt.w, []keyring.Purpose{"field"})
			if !errors.Is(err, tt.want) {
				t.Errorf("Load: err = %v, want %v", err, tt.want)
			}
			if errors.Is(tt.want, errDown) && errors.Is(err, keyring.ErrWrongWrapper) {
				t.Errorf("an unavailable wrapper is reported as the wrong wrapper: %v", err)
			}
		})
	}
}

func TestLoadDuplicateStoredKey(t *testing.T) {
	t.Parallel()
	st := keyring.NewMemoryStore()
	load(t, st, "field")
	keys, _ := st.Keys(t.Context())
	dup := &listStore{MemoryStore: st, extra: keys}
	if _, err := keyring.Load(t.Context(), dup, wrapper(t, 1), nil); !errors.Is(err, keyring.ErrMalformed) {
		t.Errorf("Load with a key listed twice: err = %v, want ErrMalformed", err)
	}
}

// listStore lists extra keys after the stored ones.
type listStore struct {
	*keyring.MemoryStore
	extra []keyring.Key
}

func (s *listStore) Keys(ctx context.Context) ([]keyring.Key, error) {
	keys, err := s.MemoryStore.Keys(ctx)
	return append(keys, s.extra...), err
}

func TestLoadRetiredPurposeGetsNextVersion(t *testing.T) {
	t.Parallel()
	st := keyring.NewMemoryStore()
	load(t, st, "field")
	if err := st.RetireKey(t.Context(), "field", 1, time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	kr := load(t, st, "field")
	if got := kr.ActiveVersion("field"); got != 2 {
		t.Errorf("ActiveVersion = %d, want 2 after the only version was retired", got)
	}
}

func TestLoadCreatesMissingCanary(t *testing.T) {
	t.Parallel()
	st := keyring.NewMemoryStore()
	w := wrapper(t, 1)
	// Keys made by a first load, then the canary lost.
	load(t, st, "field")
	keys, _ := st.Keys(t.Context())
	bare := keyring.NewMemoryStore()
	for _, k := range keys {
		_ = bare.CreateKey(t.Context(), k)
	}
	if _, err := keyring.Load(t.Context(), bare, w, nil); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c, err := bare.Canary(t.Context()); err != nil || c.WrapperID != w.ID() {
		t.Errorf("Canary = %q, %v; want one created", c.WrapperID, err)
	}
}

// conflictStore fails the first conflicts CreateKey calls with ErrConflict
// after storing the key, as if another process had created it.
type conflictStore struct {
	*keyring.MemoryStore
	mu        sync.Mutex
	conflicts int
	canary    int
}

func (s *conflictStore) CreateKey(ctx context.Context, k keyring.Key) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conflicts > 0 {
		s.conflicts--
		return keyring.ErrConflict
	}
	return s.MemoryStore.CreateKey(ctx, k)
}

func (s *conflictStore) PutCanary(ctx context.Context, c keyring.Canary, from string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.canary > 0 {
		s.canary--
		return keyring.ErrConflict
	}
	return s.MemoryStore.PutCanary(ctx, c, from)
}

func TestLoadRetriesConflicts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		conflicts, canary int
		want              error
	}{
		{"key once", 1, 0, nil},
		{"canary once", 0, 2, nil},
		{"always", 100, 0, keyring.ErrConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := &conflictStore{MemoryStore: keyring.NewMemoryStore(), conflicts: tt.conflicts, canary: tt.canary}
			_, err := keyring.Load(t.Context(), st, wrapper(t, 1), []keyring.Purpose{"field"})
			if !errors.Is(err, tt.want) {
				t.Errorf("Load: err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestRotateConflict(t *testing.T) {
	t.Parallel()
	st := keyring.NewMemoryStore()
	a := load(t, st, "field")
	b := load(t, st, "field")
	ctx := t.Context()
	if v, err := a.Rotate(ctx, "field"); err != nil || v != 2 {
		t.Fatalf("Rotate = %d, %v", v, err)
	}
	if _, err := b.Rotate(ctx, "field"); !errors.Is(err, keyring.ErrConflict) {
		t.Errorf("Rotate of a stale keyring: err = %v, want ErrConflict", err)
	}
	if err := b.Reload(ctx); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if v, err := b.Rotate(ctx, "field"); err != nil || v != 3 {
		t.Errorf("Rotate after Reload = %d, %v; want 3", v, err)
	}
	if _, err := a.Rotate(ctx, "missing"); !errors.Is(err, keyring.ErrUnknownPurpose) {
		t.Errorf("Rotate of an unknown purpose: err = %v, want ErrUnknownPurpose", err)
	}
}

func TestRotateWrapper(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := keyring.NewMemoryStore()
	wa, wb, wc := wrapper(t, 1), wrapper(t, 2), wrapper(t, 3)
	kr := load(t, st, "field", "token")
	if _, err := kr.Rotate(ctx, "field"); err != nil {
		t.Fatal(err)
	}
	if err := kr.Retire(ctx, "field", 1); err != nil {
		t.Fatal(err)
	}
	aad := keyring.AAD("a")
	sealed := seal(t, kr, "field", aad, []byte("value"))

	if _, err := keyring.RotateWrapper(ctx, st, wa, wa); !errors.Is(err, keyring.ErrSameWrapper) {
		t.Errorf("RotateWrapper to itself: err = %v, want ErrSameWrapper", err)
	}
	if _, err := keyring.RotateWrapper(ctx, st, wc, wb); !errors.Is(err, keyring.ErrWrongWrapper) {
		t.Errorf("RotateWrapper from a wrapper that never wrapped: err = %v, want ErrWrongWrapper", err)
	}
	var events []string
	audit := keyring.WithAudit(func(_ context.Context, e keyring.Event) {
		events = append(events, fmt.Sprintf("%s %s %d %v", e.Action, e.Purpose, e.Version, e.WrapperID == wb.ID()))
	})
	n, err := keyring.RotateWrapper(ctx, st, wa, wb, audit)
	if err != nil || n != 2 {
		t.Fatalf("RotateWrapper = %d, %v; want 2 keys", n, err)
	}
	slices.Sort(events)
	want := []string{"keyring.canary.rewrap  0 true", "keyring.key.rewrap field 2 true", "keyring.key.rewrap token 1 true"}
	if !slices.Equal(events, want) {
		t.Errorf("events = %q, want %q", events, want)
	}
	if _, err := keyring.Load(ctx, st, wa, nil); !errors.Is(err, keyring.ErrWrongWrapper) {
		t.Errorf("Load with the old wrapper: err = %v, want ErrWrongWrapper", err)
	}
	moved, err := keyring.Load(ctx, st, wb, nil)
	if err != nil {
		t.Fatalf("Load with the new wrapper: %v", err)
	}
	if got, err := moved.Open("field", aad, sealed); err != nil || string(got) != "value" {
		t.Errorf("Open after RotateWrapper = %q, %v", got, err)
	}
	if n, err := keyring.RotateWrapper(ctx, st, wa, wb); err != nil || n != 0 {
		t.Errorf("RotateWrapper again = %d, %v; want 0, nil", n, err)
	}
	if got, err := kr.Open("field", aad, sealed); err != nil || string(got) != "value" {
		t.Errorf("the running keyring stopped working: %q, %v", got, err)
	}
}

// rewrapFailStore fails RewrapKey after ok successful calls.
type rewrapFailStore struct {
	*keyring.MemoryStore
	ok int
}

var errRewrap = errors.New("disk full")

func (s *rewrapFailStore) RewrapKey(ctx context.Context, p keyring.Purpose, v uint32, from, to string, wrapped []byte) error {
	if s.ok == 0 {
		return errRewrap
	}
	s.ok--
	return s.MemoryStore.RewrapKey(ctx, p, v, from, to, wrapped)
}

func TestRotateWrapperResumes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mem := keyring.NewMemoryStore()
	wa, wb := wrapper(t, 1), wrapper(t, 2)
	load(t, mem, "a", "b", "c")
	st := &rewrapFailStore{MemoryStore: mem, ok: 1}
	n, err := keyring.RotateWrapper(ctx, st, wa, wb)
	if !errors.Is(err, errRewrap) || n != 1 {
		t.Fatalf("interrupted RotateWrapper = %d, %v; want 1, disk full", n, err)
	}
	for _, w := range []keyring.KeyWrapper{wa, wb} {
		if _, err := keyring.Load(ctx, mem, w, nil); !errors.Is(err, keyring.ErrWrongWrapper) {
			t.Errorf("Load halfway with %s: err = %v, want ErrWrongWrapper", w.ID(), err)
		}
	}
	n, err = keyring.RotateWrapper(ctx, mem, wa, wb)
	if err != nil || n != 2 {
		t.Fatalf("resumed RotateWrapper = %d, %v; want 2", n, err)
	}
	if _, err := keyring.Load(ctx, mem, wb, nil); err != nil {
		t.Errorf("Load after resuming: %v", err)
	}
}

func TestRotateWrapperTampered(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	wa, wb := wrapper(t, 1), wrapper(t, 2)
	tests := []struct {
		name   string
		mutate func(t *testing.T, st *keyring.MemoryStore)
	}{
		{"canary", func(t *testing.T, st *keyring.MemoryStore) {
			t.Helper()
			c, _ := st.Canary(ctx)
			c.Wrapped[len(c.Wrapped)-1] ^= 1
			if err := st.PutCanary(ctx, c, wa.ID()); err != nil {
				t.Fatal(err)
			}
		}},
		{"key", func(t *testing.T, st *keyring.MemoryStore) {
			t.Helper()
			keys, _ := st.Keys(ctx)
			w := slices.Clone(keys[0].Wrapped)
			w[len(w)-1] ^= 1
			if err := st.RewrapKey(ctx, keys[0].Purpose, keys[0].Version, wa.ID(), wa.ID(), w); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := keyring.NewMemoryStore()
			if _, err := keyring.Load(ctx, st, wa, []keyring.Purpose{"field"}); err != nil {
				t.Fatal(err)
			}
			tt.mutate(t, st)
			if _, err := keyring.RotateWrapper(ctx, st, wa, wb); !errors.Is(err, keyring.ErrWrongWrapper) {
				t.Errorf("RotateWrapper over a tampered %s: err = %v, want ErrWrongWrapper", tt.name, err)
			}
		})
	}
}

func TestAudit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	at := time.Date(2030, 5, 6, 7, 8, 9, 0, time.UTC)
	var mu sync.Mutex
	var got []keyring.Event
	st := keyring.NewMemoryStore()
	kr, err := keyring.Load(ctx, st, wrapper(t, 1), []keyring.Purpose{"field"},
		keyring.WithClock(func() time.Time { return at }),
		keyring.WithAudit(func(_ context.Context, e keyring.Event) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, e)
		}),
		keyring.WithClock(nil), keyring.WithAudit(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Rotate(ctx, "field"); err != nil {
		t.Fatal(err)
	}
	if err := kr.Retire(ctx, "field", 1); err != nil {
		t.Fatal(err)
	}
	id := wrapper(t, 1).ID()
	want := []keyring.Event{
		{Action: keyring.ActionKeyCreate, Purpose: "field", Version: 1, WrapperID: id, Time: at},
		{Action: keyring.ActionCanaryCreate, WrapperID: id, Time: at},
		{Action: keyring.ActionKeyRotate, Purpose: "field", Version: 2, WrapperID: id, Time: at},
		{Action: keyring.ActionKeyRetire, Purpose: "field", Version: 1, WrapperID: id, Time: at},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("events = %v, want %v", got, want)
	}
	keys, _ := st.Keys(ctx)
	for _, k := range keys {
		if !k.CreatedAt.Equal(at) {
			t.Errorf("CreatedAt = %v, want the clock's %v", k.CreatedAt, at)
		}
		if k.Retired() && !k.RetiredAt.Equal(at) {
			t.Errorf("RetiredAt = %v, want %v", k.RetiredAt, at)
		}
	}
}

func TestZeroKeyring(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for name, kr := range map[string]*keyring.Keyring{"zero": new(keyring.Keyring), "nil": nil} {
		if _, err := kr.Seal("field", nil, nil); !errors.Is(err, keyring.ErrUnknownPurpose) {
			t.Errorf("%s Seal: err = %v", name, err)
		}
		if _, err := kr.Open("field", nil, make([]byte, 40)); !errors.Is(err, keyring.ErrMalformed) {
			t.Errorf("%s Open: err = %v", name, err)
		}
		if _, err := kr.MAC("field", nil); !errors.Is(err, keyring.ErrUnknownPurpose) {
			t.Errorf("%s MAC: err = %v", name, err)
		}
		if _, err := kr.MACAll("field", nil); !errors.Is(err, keyring.ErrUnknownPurpose) {
			t.Errorf("%s MACAll: err = %v", name, err)
		}
		tag := append([]byte{1, 0, 0, 0, 1}, make([]byte, 32)...)
		if kr.VerifyMAC("field", nil, tag) || kr.NeedsReseal("field", make([]byte, 40)) {
			t.Errorf("%s VerifyMAC or NeedsReseal reports true", name)
		}
		if _, err := kr.Rotate(ctx, "field"); !errors.Is(err, keyring.ErrNotLoaded) {
			t.Errorf("%s Rotate: err = %v", name, err)
		}
		if err := kr.Retire(ctx, "field", 1); !errors.Is(err, keyring.ErrNotLoaded) {
			t.Errorf("%s Retire: err = %v", name, err)
		}
		if err := kr.Reload(ctx); !errors.Is(err, keyring.ErrNotLoaded) {
			t.Errorf("%s Reload: err = %v", name, err)
		}
		if kr.Status() != nil && len(kr.Status()) != 0 || kr.WrapperID() != "" || kr.ActiveVersion("field") != 0 {
			t.Errorf("%s reports state", name)
		}
	}
	var s keyring.Sealer
	if _, err := s.Seal(nil, nil); !errors.Is(err, keyring.ErrUnknownPurpose) {
		t.Errorf("zero Sealer: err = %v", err)
	}
	var h keyring.Hasher
	if _, err := h.Digest("x"); !errors.Is(err, keyring.ErrUnknownPurpose) {
		t.Errorf("zero Hasher: err = %v", err)
	}
}

func TestLoadPanicsOnNil(t *testing.T) {
	t.Parallel()
	mustPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s did not panic", name)
			}
		}()
		fn()
	}
	w := wrapper(t, 1)
	mustPanic("Load(nil store)", func() { _, _ = keyring.Load(t.Context(), nil, w, nil) })
	mustPanic("Load(nil wrapper)", func() { _, _ = keyring.Load(t.Context(), keyring.NewMemoryStore(), nil, nil) })
	mustPanic("RotateWrapper(nil)", func() { _, _ = keyring.RotateWrapper(t.Context(), keyring.NewMemoryStore(), w, nil) })
}

func TestCanceledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := keyring.Load(ctx, keyring.NewMemoryStore(), wrapper(t, 1), []keyring.Purpose{"field"}); !errors.Is(err, context.Canceled) {
		t.Errorf("Load: err = %v, want context.Canceled", err)
	}
	kr, _ := newKeyring(t)
	if _, err := kr.Rotate(ctx, "field"); !errors.Is(err, context.Canceled) {
		t.Errorf("Rotate: err = %v, want context.Canceled", err)
	}
	if _, err := keyring.RotateWrapper(ctx, keyring.NewMemoryStore(), wrapper(t, 1), wrapper(t, 2)); !errors.Is(err, context.Canceled) {
		t.Errorf("RotateWrapper: err = %v, want context.Canceled", err)
	}
}

func TestAAD(t *testing.T) {
	t.Parallel()
	seen := map[string][]string{}
	for _, parts := range [][]string{{}, {""}, {"", ""}, {"ab", "c"}, {"a", "bc"}, {"abc"}, {"a", "b", "c"}, {strings.Repeat("x", 300)}} {
		k := string(keyring.AAD(parts...))
		if prev, ok := seen[k]; ok {
			t.Errorf("AAD(%q) == AAD(%q)", parts, prev)
		}
		seen[k] = parts
	}
}

// sealer and hasher are the interfaces consumer modules define.
type sealer interface {
	Seal(aad, plaintext []byte) ([]byte, error)
	Open(aad, sealed []byte) ([]byte, error)
}

type hasher interface {
	Digest(raw string) ([]byte, error)
	Digests(raw string) ([][]byte, error)
}

func TestViews(t *testing.T) {
	t.Parallel()
	kr, _ := newKeyring(t)
	var s sealer = kr.Sealer("field")
	var h hasher = kr.Hasher("token")
	sealed, err := s.Seal([]byte("aad"), []byte("v"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := kr.Open("field", []byte("aad"), sealed); err != nil || string(got) != "v" {
		t.Errorf("Open of a Sealer value = %q, %v", got, err)
	}
	if got, err := s.Open([]byte("aad"), sealed); err != nil || string(got) != "v" {
		t.Errorf("Sealer.Open = %q, %v", got, err)
	}
	d, err := h.Digest("tok")
	if err != nil || !kr.VerifyMAC("token", []byte("tok"), d) {
		t.Errorf("Hasher.Digest = %x, %v; not a token tag", d, err)
	}
	if _, err := kr.Rotate(t.Context(), "token"); err != nil {
		t.Fatal(err)
	}
	ds, err := h.Digests("tok")
	if err != nil || len(ds) != 2 || !bytes.Equal(ds[1], d) {
		t.Errorf("Hasher.Digests = %d digests, %v; want the old digest second", len(ds), err)
	}
	fs := kr.Sealer("field")
	if fs.NeedsReseal(sealed) {
		t.Error("Sealer.NeedsReseal before rotation")
	}
	if _, err := kr.Rotate(t.Context(), "field"); err != nil {
		t.Fatal(err)
	}
	if !fs.NeedsReseal(sealed) {
		t.Error("Sealer.NeedsReseal after rotation")
	}
	if r, err := fs.Reseal([]byte("aad"), sealed); err != nil || fs.NeedsReseal(r) {
		t.Errorf("Sealer.Reseal = %v", err)
	}
}

func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	kr, st := newKeyring(t)
	other := load(t, st, "field", "token")
	ctx := t.Context()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			aad := keyring.AAD(strconv.Itoa(i))
			for range 50 {
				s, err := kr.Seal("field", aad, []byte("value"))
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := kr.Open("field", aad, s); err != nil {
					t.Error(err)
					return
				}
				tag, _ := kr.MAC("token", aad)
				_ = kr.VerifyMAC("token", aad, tag)
				_ = kr.Status()
			}
		})
	}
	wg.Go(func() {
		for range 5 {
			if _, err := kr.Rotate(ctx, "field"); err != nil {
				t.Error(err)
			}
			if err := other.Reload(ctx); err != nil {
				t.Error(err)
			}
		}
	})
	wg.Wait()
	if got := other.ActiveVersion("field"); got != 6 {
		t.Errorf("reloaded ActiveVersion = %d, want 6", got)
	}
}
