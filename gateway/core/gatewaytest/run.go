package gatewaytest

import (
	"maps"
	"sync"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// Run checks what every gateway.Classifier must do: it does not guess about
// operations it cannot know, its answer does not change, it leaves the
// operation alone and it is safe for concurrent use. Operations the classifier
// should know are for its own tests.
func Run(t *testing.T, newClassifier func(t *testing.T) gateway.Classifier) {
	t.Helper()

	unknown := map[string]gateway.Operation{
		"zero":         {},
		"connect":      {Protocol: gateway.ProtocolConnect, Host: "unknown.invalid", Port: 443},
		"unknown host": {Protocol: gateway.ProtocolHTTP, Scheme: "https", Host: "unknown.invalid", Port: 443, Method: "GET", Path: "/", Inspected: true},
		"unknown path": {Protocol: gateway.ProtocolHTTP, Scheme: "https", Host: "unknown.invalid", Port: 443, Method: "DELETE", Path: "/a/b/c/d/e/f/g/h", Inspected: true},
		"unknown verb": {Protocol: gateway.ProtocolHTTP, Scheme: "http", Host: "unknown.invalid", Port: 80, Method: "BREW", Path: "/pot", Inspected: true},
		"no path":      {Protocol: gateway.ProtocolHTTP, Host: "unknown.invalid"},
	}
	for name := range unknown {
		t.Run(name, func(t *testing.T) {
			op := unknown[name]
			t.Parallel()
			c := newClassifier(t)
			if got, resource, ok := c.Classify(op); ok {
				t.Fatalf("Classify(%s) = %q, %v, true; want an unknown operation", name, got, resource)
			}
		})
	}

	t.Run("stable and concurrent", func(t *testing.T) {
		t.Parallel()
		c := newClassifier(t)
		op := gateway.Operation{
			Protocol: gateway.ProtocolHTTP, Scheme: "https", Host: "unknown.invalid", Port: 443,
			Method: "GET", Path: "/x", Inspected: true, Resource: map[string]string{"k": "v"},
		}
		name, resource, ok := c.Classify(op)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				n, r, k := c.Classify(op)
				if n != name || k != ok || !maps.Equal(r, resource) {
					t.Errorf("Classify changed its answer: %q %v %v, then %q %v %v", name, resource, ok, n, r, k)
				}
			})
		}
		wg.Wait()
		if !maps.Equal(op.Resource, map[string]string{"k": "v"}) {
			t.Errorf("Classify changed the operation: %v", op.Resource)
		}
	})
}
