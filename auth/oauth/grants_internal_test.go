package oauth

import (
	"strconv"
	"testing"
	"time"
)

// The guard of WithLastUse stays bounded.
func TestUseGuardBounded(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, later := range map[string]time.Duration{"old claims pruned": time.Hour, "all claims live": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var g useGuard
			for i := range maxUseClaims {
				g.claim(strconv.Itoa(i), now, time.Minute)
			}
			if !g.claim("new", now.Add(later), time.Minute) || len(g.last) != 1 {
				t.Fatalf("%d claims", len(g.last))
			}
		})
	}
}
