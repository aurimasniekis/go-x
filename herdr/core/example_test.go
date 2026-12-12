package core_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// exampleCore connects a Client to a small scripted core, standing in
// for core.Dial in these examples.
func exampleCore(ctx context.Context) *core.Client {
	term := core.Terminal{
		Address: "t1", Name: "build", Argv: []string{"sh", "-c", "make"}, Cwd: "/src",
		State: core.StateLive, Labels: map[string]string{"role": "build"}, Cols: 80, Rows: 24,
	}
	handler := func(c *fakecore.Core, r fakecore.Request) bool {
		switch r.Method {
		case "terminal.run":
			done := term
			done.State, done.Reason, done.ExitCode = core.StateFinished, core.ReasonExited, new(0)
			_ = c.Reply(r, core.RunResult{Terminal: done, Output: "ok\n", Wait: &core.WaitResult{
				Terminal: "t1", Ended: true, Reason: core.WaitExit, ExitCode: new(0), Children: []core.WaitResult{},
			}})
		case "events.subscribe":
			_ = c.Reply(r, map[string]any{"seq": 1, "channel": 7, "terminals": []any{}})
			_ = c.Event(7, "event", map[string]any{"seq": 2, "type": "created", "terminal": "t1", "data": term})
			_ = c.Event(7, "event", map[string]any{
				"seq": 3, "type": "finished", "terminal": "t1",
				"data": map[string]any{"reason": "exited", "exit_code": 0, "finished_ms": 1},
			})
		case "terminal.attach":
			_ = c.Reply(r, map[string]any{"channel": 8, "terminal": term})
			_ = c.Send(8, wire.Data, []byte("building...\n"))
			_ = c.Send(8, wire.Close, []byte(`{"reason":"exited","exit_code":0}`))
		default:
			return false
		}
		return true
	}
	conn, _ := fakecore.Pipe(fakecore.Hello{}, handler)
	c, err := core.NewClient(ctx, conn)
	if err != nil {
		panic(err) // the scripted core always accepts the hello
	}
	return c
}

// Connect to the core, start a program and wait for it to exit. Use
// core.Dial (this machine's core) or core.DialCommand (any host) in
// place of exampleCore.
func Example() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	fmt.Println("core", c.Hello().Version, "offers terminal.run:", c.HasMethod("terminal.run"))
	r, err := c.Run(ctx, core.RunRequest{Argv: []string{"sh", "-c", "make"}, Cwd: "/src", Wait: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%s exited %d: %q\n", r.Address, *r.Wait.ExitCode, r.Output)
	// Output:
	// core 0.1.23 offers terminal.run: true
	// t1 exited 0: "ok\n"
}

// Follow terminals with a label, keeping a View of them up to date.
func ExampleClient_Subscribe() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	sub, err := c.Subscribe(ctx, core.SubscribeRequest{Labels: map[string]string{"role": "build"}})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = sub.Close() }()
	view := core.NewView(sub.Snapshot())
	for ev, err := range sub.All(ctx) {
		if err != nil {
			fmt.Println(err)
			return
		}
		view.Apply(ev)
		t, _ := view.Terminal(ev.Terminal)
		fmt.Println(ev.Seq, ev.Type, ev.Terminal, t.State)
		if ev.Type == core.EventFinished {
			break
		}
	}
	// Output:
	// 2 created t1 live
	// 3 finished t1 finished
}

// Attach to a terminal and copy its output until it ends.
func ExampleClient_Attach() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	s, err := c.Attach(ctx, core.AttachRequest{Terminal: "build", Cols: 80, Rows: 24})
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := io.Copy(os.Stdout, s); err != nil {
		fmt.Println(err)
		return
	}
	end, _ := s.End()
	fmt.Println("ended:", end.Reason, *end.ExitCode)
	// Output:
	// building...
	// ended: exited 0
}

// Report status from a program running in a herdr terminal.
func ExampleWriteReport() {
	r := core.Report{State: core.StatusWorking, App: "builder", Progress: new(40), Title: "Compiling"}
	fmt.Printf("%q\n", r.String())
	// Output: "\x1b]7501;state=working:progress=40:app=builder:title=Q29tcGlsaW5n\x1b\\"
}

func ExampleParseReport() {
	r, err := core.ParseReport([]byte("\x1b]7501;state=blocked:kind=permission:msg=UnVuIG1ha2U/\x07"))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(r.State, r.Kind, r.Message)
	// Output: blocked permission Run make?
}

func ExampleTemplate_MarshalText() {
	t := core.Template{
		Name: "reviewer", Description: "Read-only code review",
		Command: "claude --permission-mode plan", Body: "Review the change you are given.",
	}
	b, err := t.MarshalText()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(b))
	// Output:
	// ---
	// name: reviewer
	// description: Read-only code review
	// command: claude --permission-mode plan
	// ---
	// Review the change you are given.
}

func ExampleParseTemplate() {
	t, err := core.ParseTemplate("tester", []byte("---\ncommand: pi\nready: quiet\n---\nRun the tests.\n"))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%s: %q quiet=%t %q\n", t.Name, t.Command, t.ReadyWhenQuiet, t.Body)
	// Output: tester: "pi" quiet=true "Run the tests."
}

func ExampleConfig_MarshalText() {
	cfg := core.Config{
		Shell:       []string{"/bin/sh"},
		WaitTimeout: 5 * time.Minute,
		Notes:       new(false),
		Headless:    &core.Size{Cols: 120, Rows: 40},
	}
	b, err := cfg.MarshalText()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(b))
	// Output:
	// shell = ["/bin/sh"]
	// wait_timeout = 300.0
	// notes = false
	// headless = "120x40"
}

func ExampleView() {
	v := core.NewView(core.Snapshot{Seq: 10, Terminals: []core.Terminal{{Address: "t1", State: core.StateLive}}})
	events := []core.Event{
		{Type: core.EventTitle, Seq: 11, Terminal: "t1", Title: new("vim")},
		{Type: core.EventFinished, Seq: 12, Terminal: "t1", End: &core.TerminalEnd{Reason: core.ReasonExited, ExitCode: new(0)}},
		{Type: core.EventTitle, Seq: 9, Terminal: "t1", Title: new("old")}, // already in the snapshot
	}
	for i := range events {
		fmt.Println(events[i].Seq, v.Apply(events[i]))
	}
	t, _ := v.Terminal("t1")
	fmt.Println(t.Title, t.State, v.Seq())
	// Output:
	// 11 true
	// 12 true
	// 9 false
	// vim finished 12
}
