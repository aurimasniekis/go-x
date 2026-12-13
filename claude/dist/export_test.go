package dist

import (
	"net/http"
	"net/url"
)

// Hashes returns how many full binary hashes the manager made.
func (m *Manager) Hashes() int64 { return m.hashes.Load() }

// SetAfterHold installs a hook that runs right after Acquire took its hold.
func (m *Manager) SetAfterHold(fn func(Resolution)) { m.afterHold = fn }

// CheckRedirect exposes the manager's redirect policy for base.
func CheckRedirect(base string) func(string, int) error {
	u, _ := url.Parse(base)
	return func(target string, via int) error {
		t, _ := url.Parse(target)
		return sameHostRedirects(u)(&http.Request{URL: t}, make([]*http.Request, via))
	}
}
