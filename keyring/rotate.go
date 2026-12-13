package keyring

import (
	"context"
	"errors"
	"fmt"
)

// Rotate creates the next version of p, stores it and makes it active in
// this keyring: new values are sealed and tagged with it, while older
// versions still open and verify existing ones. Other processes keep
// sealing with the old version until they call [Keyring.Reload].
//
// It returns the new version, or an error wrapping [ErrUnknownPurpose]
// when p has no keys, [ErrConflict] when another process created the same
// version first (Reload and try again), [ErrNotLoaded] for a zero Keyring,
// or the error of the store or the wrapper.
func (kr *Keyring) Rotate(ctx context.Context, p Purpose) (uint32, error) {
	if kr == nil || kr.st == nil {
		return 0, ErrNotLoaded
	}
	kr.admin.Lock()
	defer kr.admin.Unlock()
	kr.mu.RLock()
	pk, last := kr.keys[p], kr.maxVersion[p]
	kr.mu.RUnlock()
	if pk == nil {
		return 0, fmt.Errorf("%w: %q", ErrUnknownPurpose, p)
	}
	if last == ^uint32(0) {
		return 0, fmt.Errorf("%w: %q has no versions left", ErrMalformed, p)
	}
	v := last + 1
	dk, err := kr.create(ctx, p, v)
	if err != nil {
		return 0, err
	}
	kr.mu.Lock()
	pk.versions[v] = dk
	pk.active = v
	kr.maxVersion[p] = v
	kr.mu.Unlock()
	kr.emit(ctx, ActionKeyRotate, p, v)
	return v, nil
}

// Retire retires version v of p: the store deletes its wrapped key
// material and this keyring forgets it, so values sealed or tagged with it
// no longer open or verify, anywhere, for good. Other processes keep the
// key in memory, and keep opening values with it, until they
// [Keyring.Reload]. Retire a version only after
// every process has reloaded since the rotation that replaced it and no
// stored value needs it any more (see [SealedVersion] and [TagVersion]).
//
// It returns an error wrapping [ErrActiveKey] for the active version,
// [ErrUnknownPurpose] or [ErrUnknownVersion] when the version is not
// loaded, [ErrNotLoaded] for a zero Keyring, or the error of the store.
func (kr *Keyring) Retire(ctx context.Context, p Purpose, v uint32) error {
	if kr == nil || kr.st == nil {
		return ErrNotLoaded
	}
	kr.admin.Lock()
	defer kr.admin.Unlock()
	kr.mu.RLock()
	pk := kr.keys[p]
	var loaded bool
	var active uint32
	if pk != nil {
		_, loaded = pk.versions[v]
		active = pk.active
	}
	kr.mu.RUnlock()
	switch {
	case pk == nil:
		return fmt.Errorf("%w: %q", ErrUnknownPurpose, p)
	case v == active:
		return fmt.Errorf("%w: %q version %d", ErrActiveKey, p, v)
	case !loaded:
		return fmt.Errorf("%w: %q version %d", ErrUnknownVersion, p, v)
	}
	if err := kr.st.RetireKey(ctx, p, v, kr.cfg.now()); err != nil {
		return fmt.Errorf("keyring: retire %q version %d: %w", p, v, err)
	}
	kr.mu.Lock()
	delete(pk.versions, v)
	kr.mu.Unlock()
	kr.emit(ctx, ActionKeyRetire, p, v)
	return nil
}

// RotateWrapper rewraps every key in st that is not retired, and the
// canary, from the key-encryption key of from to that of to, and returns
// how many keys it rewrapped. The data keys stay the same, so sealed
// values need no resealing. Afterwards [Load] works with to only.
//
// Each key is replaced with a compare-and-swap on its wrapper ID, and the
// canary last. If RotateWrapper stops halfway, Load fails with both
// wrappers ([ErrWrongWrapper]); run RotateWrapper again with the same
// arguments to finish: keys already wrapped by to are checked and skipped.
// Running keyrings keep working, since they hold unwrapped keys, but
// restart them with the new wrapper: a keyring's wrapper is fixed at [Load],
// so a process still configured with the old KEK fails with
// [ErrWrongWrapper] on its next [Keyring.Reload] or [Load]. Stop other processes from rotating keys while it
// runs.
//
// It returns an error wrapping [ErrSameWrapper] when from and to have the
// same ID, [ErrWrongWrapper] when a key or the canary is wrapped by neither
// or does not unwrap, [ErrConflict] when the store changed concurrently,
// or the error of st or a wrapper. Options [WithClock] and [WithAudit]
// apply. It panics if st, from or to is nil.
func RotateWrapper(ctx context.Context, st KeyStore, from, to KeyWrapper, opts ...Option) (int, error) {
	if st == nil || from == nil || to == nil {
		panic("keyring: RotateWrapper with a nil KeyStore or KeyWrapper")
	}
	if from.ID() == to.ID() {
		return 0, fmt.Errorf("%w: %q", ErrSameWrapper, from.ID())
	}
	cfg := newConfig(opts)
	emit := func(action string, p Purpose, v uint32) {
		cfg.audit(ctx, Event{Action: action, Purpose: p, Version: v, WrapperID: to.ID(), Time: cfg.now()})
	}

	canary, err := st.Canary(ctx)
	haveCanary := err == nil
	if err != nil && !errors.Is(err, ErrNotFound) {
		return 0, fmt.Errorf("keyring: read canary: %w", err)
	}
	var canaryPurposes []Purpose
	canaryFrom := haveCanary && canary.WrapperID == from.ID()
	if haveCanary {
		w := to
		if canaryFrom {
			w = from
		}
		canaryPurposes, err = checkCanary(ctx, w, canary)
		if err != nil {
			return 0, err
		}
	}

	stored, err := st.Keys(ctx)
	if err != nil {
		return 0, fmt.Errorf("keyring: list keys: %w", err)
	}
	n := 0
	for i := range stored {
		k := &stored[i]
		if k.Retired() {
			continue
		}
		if err := checkStored(k); err != nil {
			return n, err
		}
		rewrapped, err := rewrapKey(ctx, st, k, from, to)
		if err != nil {
			return n, err
		}
		if rewrapped {
			n++
			emit(ActionKeyRewrap, k.Purpose, k.Version)
		}
	}

	if canaryFrom {
		wrapped, err := to.Wrap(ctx, encodeCanary(canaryPurposes), []byte(domainCanary))
		if err != nil {
			return n, fmt.Errorf("keyring: wrap canary: %w", err)
		}
		if err := st.PutCanary(ctx, Canary{WrapperID: to.ID(), Wrapped: wrapped}, from.ID()); err != nil {
			return n, fmt.Errorf("keyring: store canary: %w", err)
		}
		emit(ActionCanaryRewrap, "", 0)
	}
	return n, nil
}

// rewrapKey moves k from from to to, or checks that to unwraps it when it
// was moved before. It reports whether it rewrapped k.
func rewrapKey(ctx context.Context, st KeyStore, k *Key, from, to KeyWrapper) (bool, error) {
	what := fmt.Sprintf("%q version %d", k.Purpose, k.Version)
	ad := wrapAD(k.Purpose, k.Version)
	switch k.WrapperID {
	case to.ID():
		raw, err := unwrap(ctx, to, k.Wrapped, ad, what)
		clear(raw)
		return false, err
	case from.ID():
	default:
		return false, fmt.Errorf("%w: %s is wrapped by %q, neither %q nor %q", ErrWrongWrapper, what, k.WrapperID, from.ID(), to.ID())
	}
	raw, err := unwrap(ctx, from, k.Wrapped, ad, what)
	if err != nil {
		return false, err
	}
	defer clear(raw)
	if len(raw) != dataKeySize {
		return false, fmt.Errorf("%w: %s: data key of %d bytes", ErrMalformed, what, len(raw))
	}
	wrapped, err := to.Wrap(ctx, raw, ad)
	if err != nil {
		return false, fmt.Errorf("keyring: wrap %s: %w", what, err)
	}
	if err := st.RewrapKey(ctx, k.Purpose, k.Version, from.ID(), to.ID(), wrapped); err != nil {
		return false, fmt.Errorf("keyring: store %s: %w", what, err)
	}
	return true, nil
}
