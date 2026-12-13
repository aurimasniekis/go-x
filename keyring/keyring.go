package keyring

import (
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Purpose names what a family of keys is used for, such as "field",
// "totp" or "token". Each purpose has its own versions and keys, so
// rotating or losing one does not affect the others, and a value sealed or
// tagged for one purpose never opens or verifies under another.
//
// A purpose is 1 to 64 bytes of lowercase letters, digits, '.', '_' and
// '-', starting with a letter or digit. It is stored with every key, so
// renaming one is a migration.
type Purpose string

// maxPurposeLen is the longest purpose name in bytes.
const maxPurposeLen = 64

// dataKeySize is the length of a data key: 32 bytes for AES-256.
const dataKeySize = 32

// maxLoadAttempts bounds how often Reload starts over after losing a race
// to other processes that create keys at the same time. Each lost race
// leaves the store with the keys the winner added, so the next attempt
// converges; 16 attempts let 8 processes that each load a new purpose at
// once all succeed (see TestLoadConcurrentNewPurposes).
const maxLoadAttempts = 16

// Domain strings that separate the uses of key material.
const (
	domainSealKey = "go-x/keyring/v1/seal-key/"
	domainMACKey  = "go-x/keyring/v1/mac-key/"
	domainSeal    = "go-x/keyring/v1/seal/"
	domainWrap    = "go-x/keyring/v1/wrap/"
	domainCanary  = "go-x/keyring/v1/canary"
	canaryValue   = "go-x/keyring canary v1"
)

// checkPurpose reports whether p is a valid purpose name.
func checkPurpose(p Purpose) error {
	if p == "" || len(p) > maxPurposeLen {
		return fmt.Errorf("%w: %d bytes, want 1 to %d", ErrInvalidPurpose, len(p), maxPurposeLen)
	}
	for i := range len(p) {
		c := p[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case i > 0 && (c == '.' || c == '_' || c == '-'):
		default:
			return fmt.Errorf("%w: %q", ErrInvalidPurpose, p)
		}
	}
	return nil
}

// dataKey is one unwrapped key version, with its derived subkeys.
type dataKey struct {
	version uint32
	aead    cipher.AEAD
	mac     []byte
}

// newDataKey derives the sealing and MAC subkeys of raw for p. It does not
// keep raw.
func newDataKey(raw []byte, p Purpose, version uint32) (*dataKey, error) {
	if len(raw) != dataKeySize {
		return nil, fmt.Errorf("%w: %q version %d: data key of %d bytes", ErrMalformed, p, version, len(raw))
	}
	sealKey, err := hkdf.Key(sha256.New, raw, nil, domainSealKey+string(p), dataKeySize)
	if err != nil {
		return nil, fmt.Errorf("keyring: derive sealing key: %w", err)
	}
	macKey, err := hkdf.Key(sha256.New, raw, nil, domainMACKey+string(p), dataKeySize)
	if err != nil {
		return nil, fmt.Errorf("keyring: derive MAC key: %w", err)
	}
	block, err := aes.NewCipher(sealKey)
	clear(sealKey)
	if err != nil {
		return nil, fmt.Errorf("keyring: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("keyring: %w", err)
	}
	return &dataKey{version: version, aead: aead, mac: macKey}, nil
}

// seal encrypts plaintext: header, nonce, ciphertext and tag.
func (k *dataKey) seal(p Purpose, aad, plaintext []byte) []byte {
	out := make([]byte, sealHeader+nonceSize, SealOverhead+len(plaintext))
	putHeader(out, k.version)
	nonce := out[sealHeader:]
	_, _ = rand.Read(nonce) // crypto/rand.Read never fails
	return k.aead.Seal(out, nonce, plaintext, sealAD(p, k.version, aad))
}

// tag returns the versioned HMAC of data.
func (k *dataKey) tag(data []byte) []byte {
	out := make([]byte, versionHeader, TagSize)
	putHeader(out, k.version)
	m := hmac.New(sha256.New, k.mac)
	m.Write(data)
	return m.Sum(out)
}

// sealAD is the associated data of a sealed value: the domain, purpose
// and version, then the caller's aad. Purposes cannot contain '/', and the
// version has a fixed length, so the encoding is unambiguous.
func sealAD(p Purpose, version uint32, aad []byte) []byte {
	ad := make([]byte, 0, len(domainSeal)+len(p)+5+len(aad))
	ad = append(ad, domainSeal...)
	ad = append(ad, p...)
	ad = append(ad, '/')
	ad = binary.BigEndian.AppendUint32(ad, version)
	return append(ad, aad...)
}

// wrapAD is the associated data a data key is wrapped with, so that a
// wrapped key cannot be moved to another purpose or version.
func wrapAD(p Purpose, version uint32) []byte {
	ad := make([]byte, 0, len(domainWrap)+len(p)+5)
	ad = append(ad, domainWrap...)
	ad = append(ad, p...)
	ad = append(ad, '/')
	return binary.BigEndian.AppendUint32(ad, version)
}

// purposeKeys holds the loaded versions of one purpose. It is changed only
// with Keyring.mu held for writing.
type purposeKeys struct {
	active   uint32
	versions map[uint32]*dataKey
}

// Keyring holds the unwrapped data keys of every purpose, and seals,
// opens and MACs with them. Create it with [Load]; it is safe for
// concurrent use. Sealing, opening and MACs work from memory and never
// touch the store; [Keyring.Rotate], [Keyring.Retire] and
// [Keyring.Reload] write or read it.
//
// The zero Keyring holds no keys: Seal, Open and MAC return
// [ErrUnknownPurpose], and Rotate, Retire and Reload return
// [ErrNotLoaded].
type Keyring struct {
	admin sync.Mutex // serializes Reload, Rotate and Retire

	mu         sync.RWMutex
	keys       map[Purpose]*purposeKeys
	maxVersion map[Purpose]uint32 // highest stored version, retired included

	st       KeyStore
	w        KeyWrapper
	purposes []Purpose
	cfg      config
}

// Load reads the keys from st, unwraps them with w and returns a
// [Keyring] holding them. Each of purposes that has no usable key yet gets
// version 1 (or the version after its retired ones), wrapped by w and
// stored. Purposes already in the store are loaded whether or not they are
// listed. The first Load on an empty store also creates the canary.
//
// Load returns an error wrapping
//   - [ErrInvalidPurpose] for an invalid name in purposes;
//   - [ErrWrongWrapper] when the canary or a key was wrapped by another
//     wrapper or does not unwrap with w (a wrong KEK);
//   - [ErrKeysMissing] when the store has a canary but no keys, or no key
//     of a purpose the canary records (its rows were lost);
//   - [ErrMalformed] when a stored key is invalid;
//   - [ErrConflict] when other processes changed the keys in every attempt;
//     retry the Load later;
//   - or the error of st or w.
//
// Load panics if st or w is nil.
func Load(ctx context.Context, st KeyStore, w KeyWrapper, purposes []Purpose, opts ...Option) (*Keyring, error) {
	if st == nil || w == nil {
		panic("keyring: Load with a nil KeyStore or KeyWrapper")
	}
	ps := make([]Purpose, 0, len(purposes))
	for _, p := range purposes {
		if err := checkPurpose(p); err != nil {
			return nil, err
		}
		if !slices.Contains(ps, p) {
			ps = append(ps, p)
		}
	}
	kr := &Keyring{st: st, w: w, purposes: ps, cfg: newConfig(opts)}
	if err := kr.Reload(ctx); err != nil {
		return nil, err
	}
	return kr, nil
}

// Reload reads the keys from the store again and replaces the loaded ones,
// creating keys for listed purposes that are new, as [Load] does. Call
// it in every process after another process rotated or retired keys, so
// that values sealed with the new version open and new values use it. On
// error the loaded keys are kept. It returns the errors of [Load], and
// [ErrNotLoaded] for a zero Keyring.
func (kr *Keyring) Reload(ctx context.Context) error {
	if kr == nil || kr.st == nil {
		return ErrNotLoaded
	}
	kr.admin.Lock()
	defer kr.admin.Unlock()
	var err error
	for range maxLoadAttempts {
		var keys map[Purpose]*purposeKeys
		var maxv map[Purpose]uint32
		keys, maxv, err = kr.load(ctx)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return err
		}
		kr.mu.Lock()
		kr.keys, kr.maxVersion = keys, maxv
		kr.mu.Unlock()
		return nil
	}
	return err
}

// load reads, checks and unwraps the stored keys and creates the missing
// ones. It returns an error wrapping ErrConflict when a concurrent writer
// won a race, so that the caller can start over.
func (kr *Keyring) load(ctx context.Context) (map[Purpose]*purposeKeys, map[Purpose]uint32, error) {
	// The canary is read before the keys: every purpose it lists had its
	// rows created before it was written, so the later read sees them.
	canary, err := kr.st.Canary(ctx)
	haveCanary := err == nil
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, nil, fmt.Errorf("keyring: read canary: %w", err)
	}
	stored, err := kr.st.Keys(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("keyring: list keys: %w", err)
	}
	var canaryPurposes []Purpose
	if haveCanary {
		canaryPurposes, err = checkCanary(ctx, kr.w, canary)
		if err != nil {
			return nil, nil, err
		}
		if len(stored) == 0 {
			return nil, nil, ErrKeysMissing
		}
	}

	keys := map[Purpose]*purposeKeys{}
	maxv := map[Purpose]uint32{}
	for i := range stored {
		k := &stored[i]
		if err := checkStored(k); err != nil {
			return nil, nil, err
		}
		maxv[k.Purpose] = max(maxv[k.Purpose], k.Version)
		if k.Retired() {
			continue
		}
		pk := keys[k.Purpose]
		if pk == nil {
			pk = &purposeKeys{versions: map[uint32]*dataKey{}}
			keys[k.Purpose] = pk
		}
		if pk.versions[k.Version] != nil {
			return nil, nil, fmt.Errorf("%w: %q version %d stored twice", ErrMalformed, k.Purpose, k.Version)
		}
		if k.WrapperID != kr.w.ID() {
			return nil, nil, fmt.Errorf("%w: %q version %d is wrapped by %q, not %q",
				ErrWrongWrapper, k.Purpose, k.Version, k.WrapperID, kr.w.ID())
		}
		raw, err := unwrap(ctx, kr.w, k.Wrapped, wrapAD(k.Purpose, k.Version), fmt.Sprintf("%q version %d", k.Purpose, k.Version))
		if err != nil {
			return nil, nil, err
		}
		dk, err := newDataKey(raw, k.Purpose, k.Version)
		clear(raw)
		if err != nil {
			return nil, nil, err
		}
		pk.versions[k.Version] = dk
		pk.active = max(pk.active, k.Version)
	}

	for _, p := range canaryPurposes {
		if _, ok := maxv[p]; !ok {
			return nil, nil, fmt.Errorf("%w: no key of %q is stored", ErrKeysMissing, p)
		}
	}

	for _, p := range kr.purposes {
		if keys[p] != nil {
			continue
		}
		if maxv[p] == ^uint32(0) {
			return nil, nil, fmt.Errorf("%w: %q has no versions left", ErrMalformed, p)
		}
		v := maxv[p] + 1
		dk, err := kr.create(ctx, p, v)
		if err != nil {
			return nil, nil, err
		}
		keys[p] = &purposeKeys{active: v, versions: map[uint32]*dataKey{v: dk}}
		maxv[p] = v
		kr.emit(ctx, ActionKeyCreate, p, v)
	}

	// Record every purpose that has keys in the canary, so that losing all
	// the rows of one later fails Load. PutCanary compares only the wrapper
	// ID, so a concurrent Load may have recorded another purpose and this
	// write overwrites it: read the keys again afterwards and start over
	// when a stored purpose is missing from the list just written.
	known := slices.Sorted(maps.Keys(maxv))
	if !haveCanary || !slices.Equal(known, canaryPurposes) {
		wrapped, err := kr.w.Wrap(ctx, encodeCanary(known), []byte(domainCanary))
		if err != nil {
			return nil, nil, fmt.Errorf("keyring: wrap canary: %w", err)
		}
		from := kr.w.ID()
		if !haveCanary {
			from = ""
		}
		if err := kr.st.PutCanary(ctx, Canary{WrapperID: kr.w.ID(), Wrapped: wrapped}, from); err != nil {
			return nil, nil, fmt.Errorf("keyring: store canary: %w", err)
		}
		if !haveCanary {
			kr.emit(ctx, ActionCanaryCreate, "", 0)
		}
		after, err := kr.st.Keys(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("keyring: list keys: %w", err)
		}
		for i := range after {
			if !slices.Contains(known, after[i].Purpose) {
				return nil, nil, fmt.Errorf("%w: purpose %q was added while the canary was written", ErrConflict, after[i].Purpose)
			}
		}
	}
	return keys, maxv, nil
}

// checkStored validates the purpose and version of a stored key.
func checkStored(k *Key) error {
	if err := checkPurpose(k.Purpose); err != nil {
		return fmt.Errorf("%w: stored key: %w", ErrMalformed, err)
	}
	if k.Version == 0 {
		return fmt.Errorf("%w: stored key %q has version 0", ErrMalformed, k.Purpose)
	}
	return nil
}

// encodeCanary returns the canary plaintext: the fixed value followed by
// one line per purpose that has keys (sorted; purposes contain no newline).
func encodeCanary(purposes []Purpose) []byte {
	b := []byte(canaryValue)
	for _, p := range purposes {
		b = append(b, '\n')
		b = append(b, p...)
	}
	return b
}

// checkCanary verifies that w wrapped c and returns the purposes it
// records.
func checkCanary(ctx context.Context, w KeyWrapper, c Canary) ([]Purpose, error) {
	if c.WrapperID != w.ID() {
		return nil, fmt.Errorf("%w: the canary is wrapped by %q, not %q", ErrWrongWrapper, c.WrapperID, w.ID())
	}
	v, err := unwrap(ctx, w, c.Wrapped, []byte(domainCanary), "the canary")
	if err != nil {
		return nil, err
	}
	head, rest, hasList := strings.Cut(string(v), "\n")
	if !hmac.Equal([]byte(head), []byte(canaryValue)) {
		return nil, fmt.Errorf("%w: the canary does not match", ErrWrongWrapper)
	}
	var ps []Purpose
	if hasList {
		for s := range strings.SplitSeq(rest, "\n") {
			p := Purpose(s)
			if checkPurpose(p) != nil {
				return nil, fmt.Errorf("%w: the canary lists an invalid purpose", ErrMalformed)
			}
			ps = append(ps, p)
		}
	}
	return ps, nil
}

// unwrap unwraps with w, turning an authentication failure into
// ErrWrongWrapper.
func unwrap(ctx context.Context, w KeyWrapper, wrapped, aad []byte, what string) ([]byte, error) {
	raw, err := w.Unwrap(ctx, wrapped, aad)
	switch {
	case errors.Is(err, ErrDecrypt):
		return nil, fmt.Errorf("%w: %s does not unwrap", ErrWrongWrapper, what)
	case err != nil:
		return nil, fmt.Errorf("keyring: unwrap %s: %w", what, err)
	}
	return raw, nil
}

// create generates, wraps and stores a new key version.
func (kr *Keyring) create(ctx context.Context, p Purpose, version uint32) (*dataKey, error) {
	raw := make([]byte, dataKeySize)
	_, _ = rand.Read(raw) // crypto/rand.Read never fails
	defer clear(raw)
	dk, err := newDataKey(raw, p, version)
	if err != nil {
		return nil, err
	}
	wrapped, err := kr.w.Wrap(ctx, raw, wrapAD(p, version))
	if err != nil {
		return nil, fmt.Errorf("keyring: wrap %q version %d: %w", p, version, err)
	}
	k := Key{Purpose: p, Version: version, WrapperID: kr.w.ID(), Wrapped: wrapped, CreatedAt: kr.cfg.now()}
	if err := kr.st.CreateKey(ctx, k); err != nil {
		return nil, fmt.Errorf("keyring: store %q version %d: %w", p, version, err)
	}
	return dk, nil
}

// emit sends an audit event.
func (kr *Keyring) emit(ctx context.Context, action string, p Purpose, version uint32) {
	kr.cfg.audit(ctx, Event{Action: action, Purpose: p, Version: version, WrapperID: kr.w.ID(), Time: kr.cfg.now()})
}

// active returns the active key of p.
func (kr *Keyring) active(p Purpose) (*dataKey, error) {
	if kr == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownPurpose, p)
	}
	kr.mu.RLock()
	defer kr.mu.RUnlock()
	pk := kr.keys[p]
	if pk == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownPurpose, p)
	}
	return pk.versions[pk.active], nil
}

// version returns version v of p.
func (kr *Keyring) version(p Purpose, v uint32) (*dataKey, error) {
	if kr == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownPurpose, p)
	}
	kr.mu.RLock()
	defer kr.mu.RUnlock()
	pk := kr.keys[p]
	if pk == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownPurpose, p)
	}
	k := pk.versions[v]
	if k == nil {
		return nil, fmt.Errorf("%w: %q version %d", ErrUnknownVersion, p, v)
	}
	return k, nil
}

// Seal encrypts plaintext with AES-256-GCM under the active key of p and
// a random nonce, and authenticates aad with it. Open needs the same p and
// aad: use aad to bind the value to where it is stored (see [AAD]), so
// that a sealed value copied to another row or column does not open. The
// result is [SealOverhead] bytes longer than plaintext and names the key
// version (see [SealedVersion]). Seal returns an error wrapping
// [ErrUnknownPurpose] when p has no keys.
func (kr *Keyring) Seal(p Purpose, aad, plaintext []byte) ([]byte, error) {
	k, err := kr.active(p)
	if err != nil {
		return nil, err
	}
	return k.seal(p, aad, plaintext), nil
}

// Open decrypts a value from [Keyring.Seal] sealed for p with aad, under
// whichever loaded version sealed it. It returns an error wrapping
// [ErrMalformed] for a value that is not sealed, [ErrUnknownPurpose] or
// [ErrUnknownVersion] when the key is not loaded, and [ErrDecrypt] when the
// value, p or aad do not match.
func (kr *Keyring) Open(p Purpose, aad, sealed []byte) ([]byte, error) {
	v, err := SealedVersion(sealed)
	if err != nil {
		return nil, err
	}
	k, err := kr.version(p, v)
	if err != nil {
		return nil, err
	}
	pt, err := k.aead.Open(nil, sealed[sealHeader:sealHeader+nonceSize], sealed[sealHeader+nonceSize:], sealAD(p, v, aad))
	if err != nil {
		return nil, fmt.Errorf("%w: %q version %d", ErrDecrypt, p, v)
	}
	return pt, nil
}

// NeedsReseal reports whether sealed was sealed for p with a version older
// than the active one, so that a background job should [Keyring.Reseal]
// it. It reports false for the active version, for a version newer than the
// active one (another process rotated and this keyring has not reloaded:
// [Keyring.Reload] first), and for a malformed value or an unknown purpose.
func (kr *Keyring) NeedsReseal(p Purpose, sealed []byte) bool {
	v, err := SealedVersion(sealed)
	if err != nil || kr == nil {
		return false
	}
	kr.mu.RLock()
	defer kr.mu.RUnlock()
	pk := kr.keys[p]
	return pk != nil && v < pk.active
}

// Reseal opens sealed and seals its plaintext again under the active key
// of p, with the same aad. Write the result back only if the stored value
// is still sealed (compare-and-swap), so that a concurrent update is not
// overwritten. It returns the errors of [Keyring.Open].
func (kr *Keyring) Reseal(p Purpose, aad, sealed []byte) ([]byte, error) {
	pt, err := kr.Open(p, aad, sealed)
	if err != nil {
		return nil, err
	}
	defer clear(pt)
	return kr.Seal(p, aad, pt)
}

// MAC returns the HMAC-SHA-256 tag of data under the active key of p:
// [TagSize] bytes that start with the key version (see [TagVersion]). Use
// it for lookup digests of tokens and recovery codes, and integrity tags.
// It returns an error wrapping [ErrUnknownPurpose] when p has no keys.
func (kr *Keyring) MAC(p Purpose, data []byte) ([]byte, error) {
	k, err := kr.active(p)
	if err != nil {
		return nil, err
	}
	return k.tag(data), nil
}

// MACAll returns the tag of data under every loaded version of p, the
// active version first and then older ones, newest first. Look a value up
// by all of them so that values tagged before a rotation still match. It
// returns an error wrapping [ErrUnknownPurpose] when p has no keys.
func (kr *Keyring) MACAll(p Purpose, data []byte) ([][]byte, error) {
	if kr == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownPurpose, p)
	}
	kr.mu.RLock()
	pk := kr.keys[p]
	var ks []*dataKey
	if pk != nil {
		ks = slices.Collect(maps.Values(pk.versions))
	}
	kr.mu.RUnlock()
	if pk == nil {
		return nil, fmt.Errorf("%w: %q", ErrUnknownPurpose, p)
	}
	slices.SortFunc(ks, func(a, b *dataKey) int { return cmp.Compare(b.version, a.version) })
	out := make([][]byte, len(ks))
	for i, k := range ks {
		out[i] = k.tag(data)
	}
	return out, nil
}

// VerifyMAC reports whether tag is the tag of data for p under the loaded
// version it names. The comparison takes constant time; the version it
// names is not secret. It reports false for a malformed tag, an unknown
// purpose or a version that is not loaded.
func (kr *Keyring) VerifyMAC(p Purpose, data, tag []byte) bool {
	v, err := TagVersion(tag)
	if err != nil {
		return false
	}
	k, err := kr.version(p, v)
	if err != nil {
		return false
	}
	return hmac.Equal(k.tag(data), tag)
}

// ActiveVersion returns the active key version of p, or 0 when p has no
// keys.
func (kr *Keyring) ActiveVersion(p Purpose) uint32 {
	if kr == nil {
		return 0
	}
	kr.mu.RLock()
	defer kr.mu.RUnlock()
	if pk := kr.keys[p]; pk != nil {
		return pk.active
	}
	return 0
}

// PurposeStatus describes the loaded keys of one purpose. It contains no
// key material.
type PurposeStatus struct {
	// Purpose is the purpose.
	Purpose Purpose
	// Active is the version Seal and MAC use.
	Active uint32
	// Versions lists the loaded versions in ascending order: the active
	// one and those not yet retired.
	Versions []uint32
}

// Status describes the loaded keys of every purpose, sorted by purpose.
// It is empty for a zero Keyring.
func (kr *Keyring) Status() []PurposeStatus {
	if kr == nil {
		return nil
	}
	kr.mu.RLock()
	defer kr.mu.RUnlock()
	out := make([]PurposeStatus, 0, len(kr.keys))
	for _, p := range slices.Sorted(maps.Keys(kr.keys)) {
		pk := kr.keys[p]
		out = append(out, PurposeStatus{Purpose: p, Active: pk.active, Versions: slices.Sorted(maps.Keys(pk.versions))})
	}
	return out
}

// WrapperID returns the ID of the key wrapper the keyring was loaded with,
// or "" for a zero Keyring.
func (kr *Keyring) WrapperID() string {
	if kr == nil || kr.w == nil {
		return ""
	}
	return kr.w.ID()
}
