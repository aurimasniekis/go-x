package coretest_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
)

// exampleT stands in for the *testing.T a test passes to coretest.New:
// the fake uses only Helper, Cleanup, Errorf and Fatalf. done runs the
// cleanups, as the test's end would.
type exampleT struct {
	testing.TB

	cleanups []func()
}

func (t *exampleT) Helper()                   {}
func (t *exampleT) Cleanup(fn func())         { t.cleanups = append(t.cleanups, fn) }
func (t *exampleT) Errorf(f string, a ...any) { fmt.Printf("error: "+f+"\n", a...) }
func (t *exampleT) Fatalf(f string, a ...any) { panic(fmt.Sprintf(f, a...)) }

func (t *exampleT) done() {
	for _, fn := range slices.Backward(t.cleanups) {
		fn()
	}
}

// This example tests code that sends a message to an agent and waits for
// its turn. The test adds the agent's terminal, plays the agent with
// OnInput (each message is a turn: working, then idle) and afterwards
// checks what was sent. In a test, pass t to New and use t.Context().
func ExampleNew() {
	t := &exampleT{}
	defer t.done()
	ctx := context.Background()

	fake := coretest.New(t)
	agent := fake.Add(core.Terminal{Name: "agent", Labels: map[string]string{"role": "review"}})
	fake.SetStatus(agent.Address, core.Status{State: core.StatusIdle})
	fake.OnInput(func(in coretest.Input) {
		if in.Send != nil {
			fake.SetStatus(in.Terminal, core.Status{State: core.StatusWorking})
			fake.SetScreen(in.Terminal, "> "+in.Send.Text+"\nLooks good.")
			fake.SetStatus(in.Terminal, core.Status{State: core.StatusIdle})
		}
	})

	// The code under test gets a real *core.Client.
	c := fake.Client(ctx)
	res, err := c.Send(ctx, core.SendRequest{Terminal: "agent", Text: "review the diff", Wait: true})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	screen, err := c.Read(ctx, core.ReadRequest{Terminal: "agent"})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println("started:", *res.Started, "turn:", res.Wait.Turn, res.Wait.Status)
	fmt.Println(screen.Text)
	fmt.Printf("sent: %q\n", fake.Sent("agent")[0].Text)
	// Output:
	// started: true turn: 1 idle
	// > review the diff
	// Looks good.
	// sent: "review the diff"
}

// This example shows how a recorder notices that output was skipped.
// Repaint makes the fake do what herdr-core does for a viewer that fell
// more than 4 MiB behind: drop the backlog and paint the screen afresh.
// An observer that negotiated resize notifications gets RESIZE first, so
// the paint's first chunk has Chunk.Repaint set: the place for a gap
// record.
func ExampleCore_Repaint() {
	t := &exampleT{}
	defer t.done()
	ctx := context.Background()

	fake := coretest.New(t)
	term := fake.Add(core.Terminal{Cols: 80, Rows: 24})
	fake.SetScreen(term.Address, "$ ")
	c := fake.Client(ctx)
	s, err := c.Attach(ctx, core.AttachRequest{
		Terminal: term.Address, Cols: 80, Rows: 24, Observe: true, ResizeNotifications: true,
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fake.Output(term.Address, []byte("make\r\n"))
	fake.SetScreen(term.Address, "$ make\nok\n$ ")
	fake.Repaint(term.Address)

	for range 4 {
		ch, err := s.Next(ctx)
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		switch {
		case ch.Kind == core.ChunkResize:
			fmt.Println("resize", ch.Size.Cols, ch.Size.Rows)
		case ch.Repaint:
			fmt.Printf("gap, then paint %q\n", ch.Data)
		default:
			fmt.Printf("output %q\n", ch.Data)
		}
	}
	// Output:
	// gap, then paint "\x1b[H\x1b[2J$ "
	// output "make\r\n"
	// resize 80 24
	// gap, then paint "\x1b[H\x1b[2J$ make\r\nok\r\n$ "
}

// This example follows a terminal through a subscription while the test
// plays its program: a turn (working, then done) and its exit.
func ExampleCore_Finish() {
	t := &exampleT{}
	defer t.done()
	ctx := context.Background()

	fake := coretest.New(t)
	term := fake.Add(core.Terminal{Name: "job"})
	c := fake.Client(ctx)
	sub, err := c.Subscribe(ctx, core.SubscribeRequest{Terminal: "job"})
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	fake.SetStatus(term.Address, core.Status{State: core.StatusWorking})
	fake.SetStatus(term.Address, core.Status{State: core.StatusDone})
	fake.Finish(term.Address, core.TerminalEnd{ExitCode: new(0)})

	for range 4 {
		ev, err := sub.Next(ctx)
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		switch ev.Type {
		case core.EventStatus:
			fmt.Println(ev.Seq, "status", ev.Status.Status.State)
		case core.EventTurn:
			fmt.Println(ev.Seq, "turn", ev.Turn.Turn, "ended", ev.Turn.State)
		case core.EventFinished:
			fmt.Println(ev.Seq, "finished", ev.End.Reason, *ev.End.ExitCode)
		default:
			fmt.Println(ev.Seq, ev.Type)
		}
	}
	// Output:
	// 2 status working
	// 3 status done
	// 4 turn 1 ended done
	// 5 finished exited 0
}
