package dreamertest_test

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/dreamer/dreamertest"
	"github.com/aurimasniekis/go-x/llm/memory"
)

// This example tests host code that runs dreams with a scripted backend:
// no model, no network. Each step is one dream's report.
func Example() {
	ctx := context.Background()
	b := memory.NewMemory()
	store, _ := memory.New(b, b, memory.WithRejectStale())

	backend := dreamertest.New(dreamertest.Step{Report: dreamer.Report{
		Summary: "Added a note.",
		Ops:     []dreamer.Op{{Kind: dreamer.OpCreate, Path: "fact.md", Content: "Siblings are released first.\n"}},
	}})
	d, _ := dreamer.New(store, backend, dreamer.WithIDs(func() string { return "d1" }))
	p, err := d.Run(ctx, dreamer.Plan{Scope: memory.MustParseScope("agent/alice"), AutoMerge: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p.Status, len(backend.Inputs()))
	// Output: merged 1
}
