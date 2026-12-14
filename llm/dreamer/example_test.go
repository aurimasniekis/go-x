package dreamer_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/memory"
)

// modelReply is what a model answers: a report as JSON text. Real code
// gets it from a provider such as llm/anthropic; the examples use the fake
// provider of llm/core/coretest.
func modelReply(r dreamer.Report) coretest.Step {
	b, _ := json.Marshal(r)
	return coretest.Step{Response: &core.Response{Parts: []core.Part{core.Text(string(b))}, Stop: core.StopEndTurn}}
}

// exampleStore is a memory store with one note, for the examples.
func exampleStore(ctx context.Context) (*memory.Store, memory.Scope) {
	b := memory.NewMemory()
	store, _ := memory.New(b, b, memory.WithRejectStale())
	scope := memory.MustParseScope("project/demo")
	_, _ = store.Commit(ctx, scope, "", []memory.Change{{
		Op: memory.OpPut, Path: "release.md",
		Data: []byte("---\nname: release\ndescription: How releases work\n---\nRun make release.\n"),
	}}, memory.Meta{Author: "alice"})
	return store, scope
}

// fixedIDs and fixedClock make the examples' output stable.
func fixedIDs() dreamer.Option {
	n := 0
	return dreamer.WithIDs(func() string { n++; return fmt.Sprintf("dream-%d", n) })
}

func fixedClock() dreamer.Option {
	return dreamer.WithClock(func() time.Time { return time.Date(2026, 12, 14, 3, 0, 0, 0, time.UTC) })
}

// This example runs one dream with a model backend, which asks any llm/core
// provider for structured ops. The dream reads a chat message as evidence,
// proposes an update citing it, and waits for review: the collection
// changes only when a reviewer accepts the proposal.
func Example() {
	ctx := context.Background()
	store, scope := exampleStore(ctx)

	provider := coretest.NewFake(modelReply(dreamer.Report{
		Summary: "Recorded the release order.",
		Ops: []dreamer.Op{{
			Kind:     dreamer.OpUpdate,
			Path:     "release.md",
			Content:  "---\nname: release\ndescription: How releases work\n---\nRun make release.\nRelease depended-on siblings first.\n",
			Reason:   "the team agreed on an order",
			Evidence: []dreamer.Ref{{ID: "chat:0", Quote: "siblings first"}},
		}},
	}))
	chat := dreamer.StaticSource("chat", dreamer.Evidence{Kind: "user", Text: "From now on we release siblings first."})

	d, err := dreamer.New(store, dreamer.Model(provider, "any-model"), dreamer.WithSources(chat), fixedIDs(), fixedClock())
	if err != nil {
		fmt.Println(err)
		return
	}
	p, err := d.Run(ctx, dreamer.Plan{Scope: scope})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p.ID, p.Status, len(p.Accepted), "accepted,", len(p.Rejected), "rejected")

	p, err = d.Accept(ctx, scope, p.ID, dreamer.Feedback{Author: "alice", Text: "Looks right."})
	if err != nil {
		fmt.Println(err)
		return
	}
	n, _ := store.Collection(scope).Read(ctx, "", "release.md")
	fmt.Println(p.Status)
	fmt.Print(n.Body)
	// Output:
	// dream-1 open 1 accepted, 0 rejected
	// merged
	// Run make release.
	// Release depended-on siblings first.
}

// This example shows the guardrails at work: a delete that cites nothing and
// an op that cites evidence the dream was never given are rejected, whatever
// the model says.
func ExampleGuards() {
	ctx := context.Background()
	store, scope := exampleStore(ctx)
	provider := coretest.NewFake(modelReply(dreamer.Report{Ops: []dreamer.Op{
		{Kind: dreamer.OpDelete, Path: "release.md"},
		{Kind: dreamer.OpCreate, Path: "new.md", Content: "A fact.\n", Evidence: []dreamer.Ref{{ID: "chat:99"}}},
	}}))
	d, _ := dreamer.New(store, dreamer.Model(provider, "any-model"), fixedIDs(), fixedClock(),
		dreamer.WithGuards(dreamer.Guards{MaxDeletes: 2}))
	p, err := d.Run(ctx, dreamer.Plan{Scope: scope})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p.Status)
	for i := range p.Rejected {
		r := &p.Rejected[i]
		fmt.Printf("%s %s: %s\n", r.Op.Kind, r.Op.Path, r.Reason)
	}
	// Output:
	// no_change
	// delete release.md: delete of "release.md" cites no evidence other than the notes it changes
	// create new.md: cites unknown evidence "chat:99"
}

// This example rejects a proposal with a comment. The next dream of the
// collection sees the feedback in its input (and in the prompt), and may
// cite it as "feedback:<id>".
func ExampleDreamer_Reject() {
	ctx := context.Background()
	store, scope := exampleStore(ctx)
	provider := coretest.NewFake(
		modelReply(dreamer.Report{Summary: "Pruned the release note.", Ops: []dreamer.Op{
			{Kind: dreamer.OpDelete, Path: "release.md", Evidence: []dreamer.Ref{{ID: "chat:m1"}}},
		}}),
		modelReply(dreamer.Report{Summary: "Nothing to do.", NoChange: true}),
	)
	chat := dreamer.StaticSource("chat", dreamer.Evidence{ID: "m1", Text: "Is the release note still right?"})
	d, _ := dreamer.New(store, dreamer.Model(provider, "any-model"), fixedIDs(), fixedClock(), dreamer.WithSources(chat))

	p, _ := d.Run(ctx, dreamer.Plan{Scope: scope})
	_, err := d.Reject(ctx, scope, p.ID, dreamer.Feedback{Author: "alice", Text: "We still release this way."})
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := d.Run(ctx, dreamer.Plan{Scope: scope}); err != nil {
		fmt.Println(err)
		return
	}
	prompt := provider.Calls()[1].Messages[0].Parts[0].Text
	block := prompt[strings.Index(prompt, "<feedback "):strings.Index(prompt, "</feedback>")]
	fmt.Print(block)
	// Output:
	// <feedback id="feedback:dream-1.1" verdict="reject" proposal="dream-1">
	// Proposal summary: Pruned the release note.
	// Op: delete release.md
	// Comment: We still release this way.
}

// This example runs a dream in workspace mode with Claude Code (package
// claude/headless): the agent edits notes as files in a workspace, and the
// dreamer turns the edits it reported into ops. Here a fake claude from
// claude/headless/headlesstest only reports a finding; real code uses
// headless.New() and a budget.
func ExampleHeadless() {
	ctx := context.Background()
	store, scope := exampleStore(ctx)
	report, _ := json.Marshal(map[string]any{
		"type": "result", "subtype": "success", "result": "done", "num_turns": 3, "total_cost_usd": 0.02,
		"usage":             map[string]any{"input_tokens": 900, "output_tokens": 120},
		"structured_output": dreamer.Report{Summary: "Memory is consistent.", NoChange: true, Findings: []dreamer.Finding{{Kind: dreamer.FindingQuestion, Text: "Is make release still used?"}}},
	})
	fake, err := headlesstest.New(headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(headlesstest.SessionID), string(report)), headlesstest.WaitEOF(),
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = fake.Close() }()

	backend := dreamer.Headless(headless.New(headless.WithBinary(fake.Path())))
	d, _ := dreamer.New(store, backend, fixedIDs(), fixedClock(),
		dreamer.WithBudget(dreamer.Budget{MaxTurns: 20, MaxCost: core.Cost{Currency: "USD", Amount: core.CostUnit / 2}}))
	p, err := d.Run(ctx, dreamer.Plan{Scope: scope})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p.Status, p.Spend.Turns, "turns", p.Spend.Cost)
	fmt.Println(p.Report.Findings[0].Kind+":", p.Report.Findings[0].Text)
	// Output:
	// no_change 3 turns 0.02 USD
	// question: Is make release still used?
}

// This example decides whether a collection is due for a dream. Hosts call
// it from their own scheduler (cron, a jobs queue) with what they know about
// activity; the library schedules nothing itself.
func ExampleDue() {
	now := time.Date(2026, 12, 14, 3, 0, 0, 0, time.UTC)
	trigger := dreamer.Trigger{Every: 24 * time.Hour, MinEvidenceBytes: 4096, IdleFor: time.Hour}
	s := dreamer.Schedule{
		LastRun:      now.Add(-30 * time.Hour),
		LastActivity: now.Add(-2 * time.Hour),
		PendingBytes: 10_000,
	}
	fmt.Println(dreamer.Due(s, now, trigger))
	s.Open = true // a proposal waits for review
	fmt.Println(dreamer.Due(s, now, trigger))
	// Output:
	// true
	// false
}

// This example reads log lines as evidence. Items are blocks of complete
// lines; the returned cursor resumes after them, and an unfinished last line
// waits for the next read.
func ExampleTextSource() {
	logs := fstest.MapFS{"app.log": {Data: []byte("deploy ok\nrollback of v2\npartial")}}
	src := dreamer.TextSource("logs", logs, []string{"app.log"})
	items, cursor, err := src.Next(context.Background(), nil, 1<<20)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, it := range items {
		fmt.Printf("%s %q\n", it.ID, it.Text)
	}
	fmt.Println(string(cursor))
	// Output:
	// app.log@0 "deploy ok\nrollback of v2\n"
	// {"app.log":25}
}
