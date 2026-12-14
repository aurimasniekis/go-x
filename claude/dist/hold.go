package dist

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sync"
)

// acquireAttempts bounds how often Acquire decides again after installing a version or after the version it held
// failed its launch check.
const acquireAttempts = 5

var errHeldUnusable = errors.New("dist: the cached copy is unusable but a running launch holds it")

var errHoldBusy = errors.New("dist: version is being removed by another process")

// fingerprint identifies a binary file as it was when this manager hashed it.
type fingerprint struct {
	dev, ino            uint64
	size                int64
	mode                fs.FileMode
	ctimeSec, ctimeNsec int64
}

// Acquire resolves req.Target (a channel or an exact version; "" means ChannelLatest) and holds the resolved version until release is called: GC never removes
// a held version, so the binary a launch resolved is still there when the launch executes it. The decision from the
// cache and the hold are taken together under GC's lock (network requests and downloads happen outside it; a version
// being installed for the launch is held while it downloads), so no GC runs between them. The caller releases the hold
// once the run is recorded where GC's inUse reads it. release may be called more than once.
//
// The hold also reaches other processes: while it is live, the version's hold file (<dir>/.<v>.hold) is locked shared,
// and GC, in this or any other process on the directory, skips a version whose hold file is locked. (A version being
// installed for the launch is protected in this process only, until it is cached.) A hold does not stop [Manager.Verify]
// from removing a version that is damaged.
//
// Acquire then checks the binary at launch (the tamper policy): when its stat fingerprint (device, inode,
// size, mode and ctime) is the one recorded when this manager last hashed it (at install or Verify), it runs as is;
// otherwise it is hashed again (about 0.35 s for 340 MB) and, when that fails, removed and resolved again. This finds a
// binary changed before the check, not one replaced between the check (Acquire) and the exec by something running as
// the node's user; that gap includes whatever launch preparation the caller does after Acquire. Runs share that uid, so the cache is
// no boundary against them. A check cut short by ctx keeps the version (Verify).
//
// An exact version that is not cached is installed first (the call waits, bounded by ctx and the download timeout). A
// channel whose target is not cached runs a fallback while the target downloads in the background (see Resolution);
// only when nothing may run does it wait for the install. Errors match ErrInvalidVersion, ErrNotFound, ErrVerify and
// ErrNoVersion, or are the ctx error. On error the returned release is nil; otherwise call it exactly when the launch
// is recorded; it is idempotent and safe for concurrent use.
func (m *Manager) Acquire(ctx context.Context, req Request) (Resolution, func(), error) {
	requested, target, perr, err := m.target(ctx, req.Target)
	if err != nil {
		return Resolution{}, nil, err
	}
	var last error
	busy := false
	pending := func() {} // the hold on a version being installed for this launch
	defer func() { pending() }()
	for attempt := 0; attempt < acquireAttempts; attempt++ {
		m.lockGC(ctx)
		res, want, err := m.pick(requested, target, perr) //nolint:contextcheck // pick only starts background installs on the manager's context
		busy = false
		switch {
		case err != nil:
		case want != "":
			m.held[want]++
		default:
			var locked bool
			if locked, err = m.lockHold(string(res.Version)); err == nil {
				if busy = !locked; !busy {
					m.held[string(res.Version)]++
				}
			}
		}
		m.gcMu.Unlock()
		pending()
		pending = func() {}
		if err != nil {
			return Resolution{}, nil, err
		}
		if busy { // another process is removing the version right now: decide again once it is gone
			last = errHoldBusy
			attempt-- // waiting is bounded by ctx, and does not use up an attempt
			select {
			case <-ctx.Done():
				return Resolution{}, nil, fmt.Errorf("dist: %w", ctx.Err())
			case <-m.clk.After(lockPoll):
			}
			continue
		}
		if want != "" {
			pending = m.releaser(want, false)
			if _, err := m.Ensure(ctx, Version(want)); err != nil {
				return Resolution{}, nil, err
			}
			continue // picked again under the lock, now from the cache
		}
		release := m.releaser(string(res.Version), true)
		if m.afterHold != nil {
			m.afterHold(res)
		}
		err = m.launchCheck(ctx, string(res.Version))
		if err == nil {
			return res, release, nil
		}
		release()
		if cerr := ctx.Err(); cerr != nil {
			return Resolution{}, nil, fmt.Errorf("dist: %w", cerr)
		}
		last = err
	}
	if last == nil {
		last = ErrNoVersion
	}
	return Resolution{}, nil, fmt.Errorf("dist %s: no usable version after %d attempts: %w", requested, acquireAttempts, last)
}

// lockGC takes GC's lock for a launch, reporting the wait to ctx's wait reporter when the lock is held (a GC pass).
func (m *Manager) lockGC(ctx context.Context) {
	if m.gcMu.TryLock() {
		return
	}
	end := m.waiting(ctx, WaitCacheLock)
	m.gcMu.Lock()
	end()
}

// holdLock is the shared lock on a version's hold file, shared by this manager's holds on the version.
type holdLock struct {
	unlock func()
	n      int
}

// lockHold takes (or joins) this manager's shared lock on version's hold file; ok is false when another process holds
// it exclusively (it is removing the version). The caller holds gcMu.
func (m *Manager) lockHold(version string) (ok bool, err error) {
	if h := m.holdLocks[version]; h != nil {
		h.n++
		return true, nil
	}
	unlock, ok, err := tryLockShared(m.holdPath(version))
	if err != nil || !ok {
		return false, err
	}
	m.holdLocks[version] = &holdLock{unlock: unlock, n: 1}
	return true, nil
}

// releaser returns the idempotent release of one hold on version; locked says the hold took lockHold's lock.
func (m *Manager) releaser(version string, locked bool) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			m.gcMu.Lock()
			defer m.gcMu.Unlock()
			if m.held[version]--; m.held[version] <= 0 {
				delete(m.held, version)
			}
			if h := m.holdLocks[version]; locked && h != nil {
				if h.n--; h.n <= 0 {
					h.unlock()
					delete(m.holdLocks, version)
				}
			}
		})
	}
}

// Held returns the versions that unreleased Acquire holds protect right now, newest first.
func (m *Manager) Held() []Version {
	m.gcMu.Lock()
	defer m.gcMu.Unlock()
	out := make([]Version, 0, len(m.held))
	for v := range m.held {
		out = append(out, Version(v))
	}
	slices.SortFunc(out, func(a, b Version) int { return CompareVersions(b, a) })
	return out
}

// launchCheck checks a held version before it runs: the cheap check, then a re-hash unless the binary's stat
// fingerprint is the one recorded when it was last hashed. A version that fails is removed (Verify).
func (m *Manager) launchCheck(ctx context.Context, version string) error {
	if _, err := m.check(version); err != nil {
		return err // removed meanwhile (GC before the hold), or damaged: Resolve installs it again
	}
	if fp, ok := m.binaryFingerprint(version); ok {
		m.mu.Lock()
		want, known := m.hashed[version]
		m.mu.Unlock()
		if known && fp == want {
			return nil
		}
	}
	if problems := m.Verify(ctx, Version(version)); problems[Version(version)] != nil {
		return problems[Version(version)]
	}
	if _, err := m.check(version); err != nil {
		return err
	}
	return nil
}

// binaryFingerprint stats version's binary through the version directory's handle (no link followed).
func (m *Manager) binaryFingerprint(version string) (fingerprint, bool) {
	vd, err := m.openVersion(version)
	if err != nil {
		return fingerprint{}, false
	}
	defer func() { _ = vd.Close() }()
	fi, err := vd.Lstat(BinaryName)
	if err != nil || !fi.Mode().IsRegular() {
		return fingerprint{}, false
	}
	return statFingerprint(fi)
}

// rememberHashed records the fingerprint of a binary this manager has just hashed (fp, ok from statFingerprint of the
// very file hashed).
func (m *Manager) rememberHashed(version string, fp fingerprint, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ok {
		m.hashed[version] = fp
	} else {
		delete(m.hashed, version)
	}
}

// forgetHashed drops a version's fingerprint (it was removed).
func (m *Manager) forgetHashed(version string) {
	m.mu.Lock()
	delete(m.hashed, version)
	m.mu.Unlock()
}
