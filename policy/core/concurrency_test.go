package policy_test

import (
	"reflect"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
)

// An Engine and a Program are shared by goroutines; run with -race.
func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	e := newEngine(t, policy.WithStandardFunctions())
	set := grant(repositoryGo())
	schema := requestSchema(t)
	p := compile(t, e, set, schema)
	in := request{Action: "repository.read", Subject: subject{"a"}, Resource: resource{Project: "a"}}
	want, err := p.Evaluate(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := e.Compile(t.Context(), set, schema); err != nil {
				t.Error(err)
			}
			for range 50 {
				got, err := p.Evaluate(t.Context(), in)
				explained, _, err2 := p.Explain(t.Context(), in)
				if err != nil || err2 != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(explained, want) {
					t.Error(got, err, err2)
					return
				}
			}
		})
	}
	wg.Wait()
}
