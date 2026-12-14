package deadline

import (
	"slices"
	"sync"
)

// Kicker is a non-blocking, coalescing wake-up signal, optionally carrying
// keys that say what changed.
//
// Any number of [Kicker.Kick] calls made before the consumer looks collapse
// into a single wake-up on [Kicker.C], and a kick never blocks, so producers
// can call it while holding locks or inside transactions' commit hooks. The
// keys of those kicks accumulate until [Kicker.Take] drains them.
//
// The zero value is ready to use. A Kicker is safe for concurrent use and
// must not be copied after first use.
type Kicker struct {
	mu   sync.Mutex
	ch   chan struct{}
	keys map[string]struct{}
}

// Kick wakes the consumer of [Kicker.C] and remembers keys for
// [Kicker.Take]. Called with no keys it is a plain wake-up. It never blocks:
// if a wake-up is already pending this one coalesces into it.
func (k *Kicker) Kick(keys ...string) {
	k.mu.Lock()
	for _, key := range keys {
		if k.keys == nil {
			k.keys = make(map[string]struct{})
		}
		k.keys[key] = struct{}{}
	}
	ch := k.chanLocked()
	k.mu.Unlock()

	select {
	case ch <- struct{}{}:
	default:
	}
}

// C returns the channel that receives one value per batch of coalesced
// kicks. It is the same channel on every call, with a buffer of one; receive
// from it from a single consumer. Receiving does not clear the keys: call
// [Kicker.Take] for them.
func (k *Kicker) C() <-chan struct{} {
	k.mu.Lock()
	defer k.mu.Unlock()

	return k.chanLocked()
}

// Take returns the distinct keys passed to [Kicker.Kick] since the last
// call, sorted, and forgets them. It returns nil when there are none. It
// does not touch a wake-up that is already pending on [Kicker.C].
func (k *Kicker) Take() []string {
	k.mu.Lock()
	defer k.mu.Unlock()

	if len(k.keys) == 0 {
		return nil
	}

	keys := make([]string, 0, len(k.keys))
	for key := range k.keys {
		keys = append(keys, key)
	}

	clear(k.keys)
	slices.Sort(keys)

	return keys
}

func (k *Kicker) chanLocked() chan struct{} {
	if k.ch == nil {
		k.ch = make(chan struct{}, 1)
	}

	return k.ch
}
