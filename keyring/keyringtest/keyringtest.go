package keyringtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/keyring"
)

// Run checks the store returned by newStore against the
// [keyring.KeyStore] contract, in subtests, including that every method
// fails with a canceled context and changes nothing. newStore must return
// a new, empty store on each call, and should register its cleanup with
// t.Cleanup.
func Run(t *testing.T, newStore func(t *testing.T) keyring.KeyStore) {
	t.Helper()
	s := suite{newStore: newStore}
	checks := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{"Empty", s.empty},
		{"RoundTrip", s.roundTrip},
		{"Duplicate", s.duplicate},
		{"Retire", s.retire},
		{"Rewrap", s.rewrap},
		{"Canary", s.canary},
		{"LostPurpose", s.lostPurpose},
		{"Copies", s.copies},
		{"ConcurrentCreate", s.concurrentCreate},
		{"Keyring", s.keyring},
		{"Canceled", s.canceled},
	}
	for _, c := range checks {
		t.Run(c.name, c.fn)
	}
}

// suite holds the arguments of one Run.
type suite struct {
	newStore func(t *testing.T) keyring.KeyStore
}

// base is the creation time of the sample keys.
func base() time.Time { return time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) }

// sample returns a sample key with wrapped material derived from version.
func sample(p keyring.Purpose, version uint32) keyring.Key {
	return keyring.Key{
		Purpose:   p,
		Version:   version,
		WrapperID: "wrapper-a",
		Wrapped:   bytes.Repeat([]byte{byte(version), 0x5a}, 30),
		CreatedAt: base().Add(time.Duration(version) * time.Second),
	}
}

// find returns the key of p and version from st.
func find(t *testing.T, st keyring.KeyStore, p keyring.Purpose, version uint32) (keyring.Key, bool) {
	t.Helper()
	keys, err := st.Keys(t.Context())
	if err != nil {
		t.Fatalf("Keys: %v", err)
	}
	var out keyring.Key
	found := 0
	for _, k := range keys {
		if k.Purpose == p && k.Version == version {
			out = k
			found++
		}
	}
	if found > 1 {
		t.Fatalf("Keys returned %q version %d %d times", p, version, found)
	}
	return out, found == 1
}

// create stores keys, failing the test on error.
func create(t *testing.T, st keyring.KeyStore, keys ...keyring.Key) {
	t.Helper()
	for _, k := range keys {
		if err := st.CreateKey(t.Context(), k); err != nil {
			t.Fatalf("CreateKey(%q, %d): %v", k.Purpose, k.Version, err)
		}
	}
}

// sameKey fails the test when got differs from want.
func sameKey(t *testing.T, got, want keyring.Key) {
	t.Helper()
	if got.Purpose != want.Purpose || got.Version != want.Version || got.WrapperID != want.WrapperID ||
		!bytes.Equal(got.Wrapped, want.Wrapped) || !got.CreatedAt.Equal(want.CreatedAt) || !got.RetiredAt.Equal(want.RetiredAt) {
		t.Errorf("key = {%q %d %q %d bytes %v %v}, want {%q %d %q %d bytes %v %v}",
			got.Purpose, got.Version, got.WrapperID, len(got.Wrapped), got.CreatedAt, got.RetiredAt,
			want.Purpose, want.Version, want.WrapperID, len(want.Wrapped), want.CreatedAt, want.RetiredAt)
	}
}

func (s suite) empty(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	keys, err := st.Keys(t.Context())
	if err != nil || len(keys) != 0 {
		t.Errorf("Keys on an empty store = %d keys, %v; want none", len(keys), err)
	}
	if _, err := st.Canary(t.Context()); !errors.Is(err, keyring.ErrNotFound) {
		t.Errorf("Canary on an empty store: err = %v, want ErrNotFound", err)
	}
}

func (s suite) roundTrip(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	want := []keyring.Key{sample("field", 1), sample("field", 2), sample("token", 1)}
	create(t, st, want...)
	keys, err := st.Keys(t.Context())
	if err != nil {
		t.Fatalf("Keys: %v", err)
	}
	if len(keys) != len(want) {
		t.Fatalf("Keys returned %d keys, want %d", len(keys), len(want))
	}
	for _, w := range want {
		got, ok := find(t, st, w.Purpose, w.Version)
		if !ok {
			t.Errorf("%q version %d missing", w.Purpose, w.Version)
			continue
		}
		sameKey(t, got, w)
		if got.Retired() {
			t.Errorf("%q version %d is retired after CreateKey", w.Purpose, w.Version)
		}
	}
}

func (s suite) duplicate(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	create(t, st, sample("field", 1))
	dup := sample("field", 1)
	dup.WrapperID = "wrapper-b"
	if err := st.CreateKey(t.Context(), dup); !errors.Is(err, keyring.ErrConflict) {
		t.Errorf("CreateKey of an existing version: err = %v, want ErrConflict", err)
	}
	got, _ := find(t, st, "field", 1)
	sameKey(t, got, sample("field", 1))
	create(t, st, sample("other", 1))
}

func (s suite) retire(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	create(t, st, sample("field", 1), sample("field", 2))
	at := base().Add(time.Hour)
	if err := st.RetireKey(t.Context(), "field", 1, at); err != nil {
		t.Fatalf("RetireKey: %v", err)
	}
	got, ok := find(t, st, "field", 1)
	if !ok {
		t.Fatal("retired key missing from Keys")
	}
	if !got.RetiredAt.Equal(at) || len(got.Wrapped) != 0 {
		t.Errorf("retired key: RetiredAt = %v, %d wrapped bytes; want %v and none", got.RetiredAt, len(got.Wrapped), at)
	}
	if err := st.RetireKey(t.Context(), "field", 1, at.Add(time.Hour)); err != nil {
		t.Errorf("RetireKey again: %v, want nil", err)
	}
	if got, _ := find(t, st, "field", 1); !got.RetiredAt.Equal(at) {
		t.Errorf("RetireKey again changed RetiredAt to %v", got.RetiredAt)
	}
	if err := st.RetireKey(t.Context(), "field", 9, at); !errors.Is(err, keyring.ErrNotFound) {
		t.Errorf("RetireKey of a missing key: err = %v, want ErrNotFound", err)
	}
	if err := st.CreateKey(t.Context(), sample("field", 1)); !errors.Is(err, keyring.ErrConflict) {
		t.Errorf("CreateKey of a retired version: err = %v, want ErrConflict", err)
	}
	if got, _ := find(t, st, "field", 2); got.Retired() {
		t.Error("RetireKey retired another version")
	}
}

func (s suite) rewrap(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	create(t, st, sample("field", 1), sample("field", 2))
	ctx := t.Context()
	wrapped := bytes.Repeat([]byte{0xc3}, 61)
	if err := st.RewrapKey(ctx, "field", 1, "wrapper-a", "wrapper-b", wrapped); err != nil {
		t.Fatalf("RewrapKey: %v", err)
	}
	want := sample("field", 1)
	want.WrapperID, want.Wrapped = "wrapper-b", wrapped
	got, _ := find(t, st, "field", 1)
	sameKey(t, got, want)
	if err := st.RewrapKey(ctx, "field", 1, "wrapper-a", "wrapper-c", wrapped); !errors.Is(err, keyring.ErrConflict) {
		t.Errorf("RewrapKey from a stale wrapper: err = %v, want ErrConflict", err)
	}
	if err := st.RewrapKey(ctx, "field", 7, "wrapper-a", "wrapper-b", wrapped); !errors.Is(err, keyring.ErrNotFound) {
		t.Errorf("RewrapKey of a missing key: err = %v, want ErrNotFound", err)
	}
	if err := st.RetireKey(ctx, "field", 2, base()); err != nil {
		t.Fatalf("RetireKey: %v", err)
	}
	if err := st.RewrapKey(ctx, "field", 2, "wrapper-a", "wrapper-b", wrapped); !errors.Is(err, keyring.ErrConflict) {
		t.Errorf("RewrapKey of a retired key: err = %v, want ErrConflict", err)
	}
}

func (s suite) canary(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	ctx := t.Context()
	a := keyring.Canary{WrapperID: "wrapper-a", Wrapped: []byte("canary-a")}
	b := keyring.Canary{WrapperID: "wrapper-b", Wrapped: []byte("canary-b")}
	if err := st.PutCanary(ctx, b, "wrapper-a"); !errors.Is(err, keyring.ErrConflict) {
		t.Errorf("PutCanary replacing a missing canary: err = %v, want ErrConflict", err)
	}
	if err := st.PutCanary(ctx, a, ""); err != nil {
		t.Fatalf("PutCanary: %v", err)
	}
	if err := st.PutCanary(ctx, b, ""); !errors.Is(err, keyring.ErrConflict) {
		t.Errorf("PutCanary creating a second canary: err = %v, want ErrConflict", err)
	}
	if err := st.PutCanary(ctx, b, "wrapper-x"); !errors.Is(err, keyring.ErrConflict) {
		t.Errorf("PutCanary from a stale wrapper: err = %v, want ErrConflict", err)
	}
	got, err := st.Canary(ctx)
	if err != nil || got.WrapperID != a.WrapperID || !bytes.Equal(got.Wrapped, a.Wrapped) {
		t.Errorf("Canary = %q, %v; want %q", got.WrapperID, err, a.WrapperID)
	}
	if err := st.PutCanary(ctx, b, "wrapper-a"); err != nil {
		t.Fatalf("PutCanary replacing: %v", err)
	}
	got, err = st.Canary(ctx)
	if err != nil || got.WrapperID != b.WrapperID || !bytes.Equal(got.Wrapped, b.Wrapped) {
		t.Errorf("Canary after replacing = %q, %v; want %q", got.WrapperID, err, b.WrapperID)
	}
}

// lostPurpose checks that Load fails with ErrKeysMissing when all rows of
// one purpose disappear while another purpose's rows remain, and that the
// error survives a wrapper rotation.
func (s suite) lostPurpose(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	ctx := t.Context()
	wa, err := keyring.NewLocalWrapper(bytes.Repeat([]byte{0x11}, keyring.KEKSize))
	if err != nil {
		t.Fatal(err)
	}
	wb, err := keyring.NewLocalWrapper(bytes.Repeat([]byte{0x22}, keyring.KEKSize))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keyring.Load(ctx, st, wa, []keyring.Purpose{"alpha"}); err != nil {
		t.Fatalf("Load alpha: %v", err)
	}
	// A later Load adds a purpose to an existing canary.
	if _, err := keyring.Load(ctx, st, wa, []keyring.Purpose{"alpha", "beta"}); err != nil {
		t.Fatalf("Load alpha and beta: %v", err)
	}
	if _, err := keyring.RotateWrapper(ctx, st, wa, wb); err != nil {
		t.Fatalf("RotateWrapper: %v", err)
	}
	keys, err := st.Keys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate losing the rows of beta by loading a copy without them.
	lost := keyring.NewMemoryStore()
	for _, k := range keys {
		if k.Purpose != "beta" {
			create(t, lost, k)
		}
	}
	c, err := st.Canary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := lost.PutCanary(ctx, c, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := keyring.Load(ctx, lost, wb, []keyring.Purpose{"alpha", "beta"}); !errors.Is(err, keyring.ErrKeysMissing) {
		t.Errorf("Load with beta's keys lost: err = %v, want ErrKeysMissing", err)
	}
	if _, err := keyring.Load(ctx, st, wb, []keyring.Purpose{"alpha", "beta"}); err != nil {
		t.Errorf("Load of the intact store: %v", err)
	}
}

func (s suite) copies(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	ctx := t.Context()
	k := sample("field", 1)
	create(t, st, k)
	k.Wrapped[0] ^= 0xff
	got, _ := find(t, st, "field", 1)
	sameKey(t, got, sample("field", 1))
	got.Wrapped[0] ^= 0xff
	again, _ := find(t, st, "field", 1)
	sameKey(t, again, sample("field", 1))

	c := keyring.Canary{WrapperID: "wrapper-a", Wrapped: []byte("canary")}
	if err := st.PutCanary(ctx, c, ""); err != nil {
		t.Fatalf("PutCanary: %v", err)
	}
	c.Wrapped[0] = 'X'
	gc, err := st.Canary(ctx)
	if err != nil || string(gc.Wrapped) != "canary" {
		t.Errorf("Canary = %q, %v; the store kept the caller's slice", gc.Wrapped, err)
	}
}

// canceled checks that every method fails with context.Canceled when ctx is
// already done, and that the failed calls change nothing.
func (s suite) canceled(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	create(t, st, sample("field", 1))
	before := snapshot(t, st)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, keysErr := st.Keys(ctx)
	_, canaryErr := st.Canary(ctx)
	errs := map[string]error{
		"Keys":      keysErr,
		"CreateKey": st.CreateKey(ctx, sample("field", 2)),
		"RetireKey": st.RetireKey(ctx, "field", 1, base().Add(time.Hour)),
		"RewrapKey": st.RewrapKey(ctx, "field", 1, "wrapper-a", "wrapper-b", bytes.Repeat([]byte{0xc3}, 61)),
		"Canary":    canaryErr,
		"PutCanary": st.PutCanary(ctx, keyring.Canary{WrapperID: "wrapper-a", Wrapped: []byte("canary")}, ""),
	}
	for name, err := range errs {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s with a canceled context: err = %v, want context.Canceled", name, err)
		}
	}
	if after := snapshot(t, st); after != before {
		t.Errorf("calls with a canceled context changed the store: %s, was %s", after, before)
	}
}

// snapshot describes the keys and the canary of st, for comparing a store
// before and after a call.
func snapshot(t *testing.T, st keyring.KeyStore) string {
	t.Helper()
	keys, keysErr := st.Keys(t.Context())
	c, canaryErr := st.Canary(t.Context())
	return fmt.Sprintf("%v %v | %q %x %v", keys, keysErr, c.WrapperID, c.Wrapped, canaryErr)
}

func (s suite) concurrentCreate(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			k := sample("field", 1)
			k.WrapperID = "wrapper-" + string(rune('a'+i))
			errs[i] = st.CreateKey(t.Context(), k)
		})
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, keyring.ErrConflict):
			t.Errorf("concurrent CreateKey: %v", err)
		}
	}
	if won != 1 {
		t.Errorf("%d concurrent CreateKey calls of one version succeeded, want 1", won)
	}
}

// keyring runs a keyring over the store: load, seal, rotate, reload in a
// second keyring, retire, and rotate the key-encryption key.
func (s suite) keyring(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	ctx := t.Context()
	kekA := bytes.Repeat([]byte{0x11}, keyring.KEKSize)
	kekB := bytes.Repeat([]byte{0x22}, keyring.KEKSize)
	wa, err := keyring.NewLocalWrapper(kekA)
	if err != nil {
		t.Fatal(err)
	}
	wb, err := keyring.NewLocalWrapper(kekB)
	if err != nil {
		t.Fatal(err)
	}
	clock := base
	purposes := []keyring.Purpose{"field"}
	kr, err := keyring.Load(ctx, st, wa, purposes, keyring.WithClock(clock))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	aad := keyring.AAD("table", "column", "row-1")
	old, err := kr.Seal("field", aad, []byte("value"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	v, err := kr.Rotate(ctx, "field")
	if err != nil || v != 2 {
		t.Fatalf("Rotate = %d, %v; want 2", v, err)
	}
	other, err := keyring.Load(ctx, st, wa, purposes)
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if got := other.ActiveVersion("field"); got != 2 {
		t.Errorf("second keyring's active version = %d, want 2", got)
	}
	resealed, err := other.Reseal("field", aad, old)
	if err != nil {
		t.Fatalf("Reseal: %v", err)
	}
	if err := kr.Retire(ctx, "field", 1); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	if _, err := rotateAndOpen(ctx, st, wa, wb, purposes, aad, resealed); err != nil {
		t.Fatal(err)
	}
}

// rotateAndOpen moves the keys from wa to wb, loads them with wb and opens
// sealed.
func rotateAndOpen(ctx context.Context, st keyring.KeyStore, wa, wb keyring.KeyWrapper, purposes []keyring.Purpose, aad, sealed []byte) ([]byte, error) {
	if _, err := keyring.RotateWrapper(ctx, st, wa, wb); err != nil {
		return nil, err
	}
	kr, err := keyring.Load(ctx, st, wb, purposes)
	if err != nil {
		return nil, err
	}
	return kr.Open("field", aad, sealed)
}
