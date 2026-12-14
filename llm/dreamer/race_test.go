package dreamer_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
	"github.com/aurimasniekis/go-x/llm/memory"
)

// TestConcurrentDreams runs dreams and reviews of several collections at
// once on one Dreamer; with -race it checks the documented safety.
func TestConcurrentDreams(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	b := dreamertest.New()
	const n = 6
	for range n {
		b.Push(dreamertest.Step{Report: dreamer.Report{Ops: []dreamer.Op{{Kind: dreamer.OpCreate, Path: "a.md", Content: "x\n"}}}})
	}
	d := newDreamer(t, s, b)
	var wg sync.WaitGroup
	errs := make(chan error, 2*n)
	for i := range n {
		wg.Go(func() {
			scope := memory.Scope{"agent", fmt.Sprintf("a%d", i)}
			p, err := d.Run(t.Context(), dreamer.Plan{Scope: scope})
			if err != nil {
				errs <- err
				return
			}
			if _, err := d.Comment(t.Context(), scope, p.ID, dreamer.Feedback{Text: "ok"}); err != nil {
				errs <- err
			}
			if _, err := d.Accept(t.Context(), scope, p.ID, dreamer.Feedback{}); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for i := range n {
		if _, ok := read(t, s, memory.Scope{"agent", fmt.Sprintf("a%d", i)}, "a.md"); !ok {
			t.Errorf("a%d not merged", i)
		}
	}
}
