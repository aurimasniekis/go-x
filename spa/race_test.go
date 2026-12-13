package spa_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/spa"
)

// TestConcurrentRequests serves many requests at once; run with -race.
func TestConcurrentRequests(t *testing.T) {
	t.Parallel()
	h := newHandler(t, testTree(), spa.WithNonce(nil, "n"), spa.WithCSP(spa.NonceCSP), spa.WithETag())
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			for _, target := range []string{"/", "/route", "/assets/app-1a2b.js", "/missing.js"} {
				rec := do(t, h, http.MethodGet, target)
				if target == "/" && !strings.Contains(rec.Body.String(), "nonce=") {
					t.Errorf("worker %d: shell without nonce", i)
				}
			}
		})
	}
	wg.Wait()
}
