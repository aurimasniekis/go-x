package oauth

import "maps"

// Snapshot returns a function that puts the store back as it is now, so that
// a test can roll a transaction back.
func (m *MemoryStore[S]) Snapshot() (restore func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	clients, requests, codes := maps.Clone(m.clients), maps.Clone(m.requests), maps.Clone(m.codes)
	grants, tokens := maps.Clone(m.grants), maps.Clone(m.tokens)
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.clients, m.requests, m.codes = maps.Clone(clients), maps.Clone(requests), maps.Clone(codes)
		m.grants, m.tokens = maps.Clone(grants), maps.Clone(tokens)
	}
}
