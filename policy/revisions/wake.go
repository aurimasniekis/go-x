package revisions

import "sync"

// hub wakes the long polls of this process. A wake-up carries nothing: whoever
// is woken reads the store again.
type hub struct {
	mu   sync.Mutex
	subs map[string]map[chan struct{}]struct{}
}

// subscribe returns a channel that receives after a wake of name, and the
// function that ends the subscription.
func (h *hub) subscribe(name string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs == nil {
		h.subs = map[string]map[chan struct{}]struct{}{}
	}
	if h.subs[name] == nil {
		h.subs[name] = map[chan struct{}]struct{}{}
	}
	h.subs[name][ch] = struct{}{}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.subs[name], ch)
		if len(h.subs[name]) == 0 {
			delete(h.subs, name)
		}
	}
}

func (h *hub) wake(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[name] {
		select {
		case ch <- struct{}{}:
		default: // it is already due to look
		}
	}
}

// Wake tells the long polls that wait in this process, on handlers of this
// Store, that name may have changed, so that they look now and not at their
// next recheck. [Store.Activate] does it itself; call it after the transaction
// of [Store.ActivateTx] has committed, or when something says that another
// process activated. It is only a hint: it never blocks, and losing it costs at
// most the recheck interval ([WithRecheckInterval]).
func (s *Store) Wake(name string) { s.waiters.wake(name) }
