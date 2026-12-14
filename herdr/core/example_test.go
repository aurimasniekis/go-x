package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/hostexec"
)

// Connect to the core, start a program and wait for it to exit. The
// examples run against a scripted core (exampleCore); use [Dial] (this
// machine's core) or [DialCommand] (any host) in its place.
//
// [Client.Hello] says what the core offers. Typed methods check it
// themselves and fail with [ErrUnsupported] before sending anything.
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

// Start a program with credentials in its environment. [RunRequest.Env]
// is stored by the core in plaintext, so secrets go in
// [RunRequest.SecretEnv]: they reach the program through a 0600 file the
// program's launch line deletes, and are never stored.
//
//nolint:testableexamples // needs a core whose machine has a POSIX shell, so it is compiled, not run
func ExampleRunRequest_secretEnv() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	_, err := c.Run(ctx, core.RunRequest{
		Argv:      []string{"deploy", "--prod"},
		Env:       map[string]string{"REGION": "eu"},
		SecretEnv: map[string]string{"API_TOKEN": os.Getenv("API_TOKEN")},
	})
	if err != nil {
		fmt.Println(err)
	}
}

// Connect to the core of this machine. [Dial] resolves the socket as hc
// does and never starts a core: when none runs it fails with
// [ErrNotRunning], and [CLI.StartServer] starts one.
//
//nolint:testableexamples // needs a running herdr-core, so it is compiled, not run
func ExampleDial() {
	ctx := context.Background()
	c, err := core.Dial(ctx, core.WithSession("ci"))
	if errors.Is(err, core.ErrNotRunning) {
		fmt.Println("no core runs in session ci: start one with hc server start")
		return
	}
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close() }()
	fmt.Println("connected to", c.Hello().Core.Name)
}

// Connect to the core of an SSH host through "herdr-core connect" run
// there. [WithNoAutostart] checks that a core already runs instead of
// letting hc start one with the SSH session's environment.
//
//nolint:testableexamples // needs a running herdr-core, so it is compiled, not run
func ExampleDialCommand() {
	ctx := context.Background()
	h, err := hostexec.SSH("deploy@build.example.com")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = h.Close() }()

	c, err := core.DialCommand(ctx, h, core.WithSession("ci"), core.WithNoAutostart())
	switch {
	case errors.Is(err, hostexec.ErrNotFound):
		fmt.Println("herdr-core is not installed on", h)
		return
	case errors.Is(err, core.ErrNotRunning):
		fmt.Println("no core runs on", h)
		return
	case err != nil:
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close() }()

	l, err := c.List(ctx, core.ListRequest{})
	if err != nil {
		fmt.Println(err)
		return
	}
	for i := range l.Terminals {
		t := &l.Terminals[i]
		fmt.Println(t.Address, t.Name, t.State)
	}
}

// Speak the protocol over a connection you opened yourself: here the
// core's Unix socket on an SSH host, reached through hostexec.Host.DialUnix.
// [DialCommand] is usually simpler; NewClient is for transports it does
// not cover.
//
//nolint:testableexamples // needs a running herdr-core, so it is compiled, not run
func ExampleNewClient() {
	ctx := context.Background()
	h, err := hostexec.SSH("build.example.com")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = h.Close() }()

	conn, err := h.DialUnix(ctx, "/run/user/1000/herdr-core/default.sock")
	if err != nil {
		fmt.Println(err)
		return
	}
	c, err := core.NewClient(ctx, conn) // owns conn from here on
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = c.Close() }()
	fmt.Println(c.Hello().Version)
}

// A program running inside a terminal finds its own address, so the
// core knows who is calling ([WithCaller]): a parent that reads its
// child has seen its news.
func ExampleCallerFromEnv() {
	env := map[string]string{
		"HC_TERMINAL_ID":     "t3",
		"HC_TERMINAL_SOCKET": "/run/user/1000/herdr-core/default.sock",
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }

	fmt.Printf("%q\n", core.CallerFromEnv(lookup, "/run/user/1000/herdr-core/default.sock"))
	fmt.Printf("%q\n", core.CallerFromEnv(lookup, "/run/user/1000/herdr-core/other.sock"))
	// Output:
	// "t3"
	// ""
}

// Type a message into an agent's terminal, then wait for the turn it
// started. A wait that reaches its timeout is a check-in, not an error:
// Ended is false and the program still works, so wait again.
func ExampleClient_Send() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	s, err := c.Send(ctx, core.SendRequest{Terminal: "build", Text: "Run the tests"})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("sent at turn", s.Turn, "started:", *s.Started)

	for {
		w, err := c.Wait(ctx, core.WaitRequest{Terminal: "build", Timeout: 5 * time.Minute})
		if err != nil {
			fmt.Println(err)
			return
		}
		if !w.Ended {
			fmt.Println("still", w.Status)
			continue
		}
		fmt.Println("ended:", w.Reason, w.Status, "turn", w.Turn)
		break
	}
	// Output:
	// sent at turn 3 started: true
	// still working
	// ended: status done turn 4
}

// Read a terminal's screen as text, with Lines of history above it.
// Complete is false when part of it may be missing; Why says why.
func ExampleClient_Read() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	s, err := c.Read(ctx, core.ReadRequest{Terminal: "build", Lines: 100})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(s.How, s.Complete)
	fmt.Print(s.Text)
	// Output:
	// screen true
	// $ make
	// ok
	// $
}

// Press named keys, encoded for the program's keyboard mode.
func ExampleClient_Keys() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	k, err := c.Keys(ctx, "build", "ctrl+c", "up", "enter")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(k.Status, k.Turn)

	_, err = c.Keys(ctx, "build") // no keys: refused before sending
	fmt.Println(errors.Is(err, core.ErrInvalid))
	// Output:
	// idle 4
	// true
}

// Drop a file beside a terminal, then tell its program where it is. Put
// types nothing itself.
func ExampleClient_Put() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	p, err := c.Put(ctx, core.PutRequest{Terminal: "build", Name: "failures.txt", Data: []byte("TestParse\n")})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p.Path, p.Bytes)
	if _, err := c.Send(ctx, core.SendRequest{Terminal: "build", Text: "Fix the tests listed in " + p.Path}); err != nil {
		fmt.Println(err)
	}
	// Output: /tmp/hc-put/t1/failures.txt 10
}

// Run one command to completion without a terminal, here or with On on
// a machine the core added. A nonzero exit or a timeout is a result,
// not an error.
func ExampleClient_Exec() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	r, err := c.Exec(ctx, core.ExecRequest{Argv: []string{"uname", "-s"}, Timeout: 10 * time.Second})
	if err != nil {
		fmt.Println(err)
		return
	}
	switch {
	case r.TimedOut:
		fmt.Println("timed out")
	case r.Code == nil:
		fmt.Println("ended by signal", *r.Signal)
	default:
		fmt.Printf("exit %d in %s: %q\n", *r.Code, r.Elapsed, r.Stdout)
	}
	// Output: exit 0 in 12ms: "Linux\n"
}

// Write a file, edit it in place and read it back, all through the
// core. Every Edit's Old must occur exactly once; all edits apply or
// none does.
func ExampleClient_EditFile() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	f := core.FileRequest{Path: "notes.md", Cwd: "/src"}
	if _, err := c.WriteFile(ctx, f, []byte("status: draft\nowner: none\n")); err != nil {
		fmt.Println(err)
		return
	}
	if _, err := c.EditFile(ctx, f, core.Edit{Old: "draft", New: "ready"}, core.Edit{Old: "none", New: "ci"}); err != nil {
		fmt.Println(err)
		return
	}
	r, err := c.ReadFile(ctx, f, 0, 0) // from the first line, all lines
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%d lines:\n%s", r.Lines, r.Text)
	// Output:
	// 2 lines:
	// status: ready
	// owner: ci
}

// Update a shared document with a read-modify-write loop. SetDoc
// succeeds only if the version still matches; on [KindConflict] read
// again and retry.
func ExampleClient_SetDoc() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	for {
		d, err := c.GetDoc(ctx, "build-stats", "")
		if err != nil {
			fmt.Println(err)
			return
		}
		var stats struct {
			Runs int `json:"runs"`
		}
		if err := json.Unmarshal(d.Value, &stats); err != nil {
			fmt.Println(err)
			return
		}
		stats.Runs++
		value, _ := json.Marshal(stats)
		v, err := c.SetDoc(ctx, core.SetDocRequest{Name: "build-stats", Value: value, Version: d.Version})
		if core.KindOf(err) == core.KindConflict {
			fmt.Println("conflict, retrying")
			continue
		}
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Printf("runs=%d version=%d\n", stats.Runs, v)
		return
	}
	// Output:
	// conflict, retrying
	// runs=3 version=3
}

// Reach a raw method by name. Call does not check that the core offers
// the method; typed methods do.
func ExampleClient_Call() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	var t struct {
		Address string `json:"address"`
		State   string `json:"state"`
	}
	if err := c.Call(ctx, "terminal.get", map[string]string{"terminal": "build"}, &t); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(t.Address, t.State)
	// Output: t1 live
}

// Follow terminals with a label, keeping a [View] of them up to date.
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

// Attach to a terminal and copy its output until it ends. A [Stream] is
// an io.ReadWriter: Read skips size notices, and Write types into the
// terminal.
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

// Read a stream chunk by chunk, to apply size notices before the output
// that follows them, as a terminal emulator must. Next returns io.EOF
// once the core ends the stream; End then says why.
func ExampleStream_Next() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	s, err := c.Attach(ctx, core.AttachRequest{Terminal: "build", Cols: 80, Rows: 24, Observe: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = s.Close() }()
	for {
		ch, err := s.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			fmt.Println(err)
			return
		}
		switch ch.Kind {
		case core.ChunkResize, core.ChunkSizeControl:
			fmt.Printf("resize to %dx%d\n", ch.Size.Cols, ch.Size.Rows)
		case core.ChunkOutput:
			fmt.Printf("output %q\n", ch.Data)
		}
	}
	end, ok := s.End()
	fmt.Println(ok, end.Reason)
	// Output:
	// resize to 80x24
	// output "building...\n"
	// true exited
}

// Branch on what went wrong: errors from the core carry an
// [ErrorKind], and arguments this package rejects wrap [ErrInvalid]
// without a round trip.
func ExampleKindOf() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	_, err := c.Get(ctx, "review")
	switch core.KindOf(err) {
	case core.KindNotFound:
		fmt.Println("not found")
	case "":
		fmt.Println("not an error from the core:", err)
	default:
		fmt.Println(err)
	}
	if e, ok := errors.AsType[*core.Error](err); ok {
		fmt.Println(e.Method, e.Kind, e.Hint)
	}
	fmt.Println(err)
	// Output:
	// not found
	// terminal.get not_found hc list shows the terminals
	// core: terminal.get: not_found: no terminal review (hc list shows the terminals)
}

// Add a container as a machine of the core, reached through its engine
// on the core's machine. Terminals then run there with On; their
// addresses are "sandbox/t1" and so on.
func ExampleMachineVia() {
	ctx := context.Background()
	c := exampleCore(ctx)
	defer func() { _ = c.Close() }()

	box, err := hostexec.Docker("sandbox")
	if err != nil {
		fmt.Println(err)
		return
	}
	req, err := core.MachineVia(box, "sandbox")
	if err != nil {
		fmt.Println(err)
		return
	}
	req.Temporary = true // keep it out of pickers and sidebars
	fmt.Println(req.Via)

	m, err := c.AddMachine(ctx, req)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(m.Name, m.Via, m.Version)
	// Output:
	// docker exec -i sandbox /bin/sh -c
	// sandbox true 0.1.23
}

// Write a status report from a program running in a herdr terminal, so
// the core knows when it works, is blocked or is done.
func ExampleWriteReport() {
	var out strings.Builder // os.Stdout in a real program
	r := core.Report{State: core.StatusWorking, App: "builder", Progress: new(40), Title: "Compiling"}
	if err := core.WriteReport(&out, r); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%q\n", out.String())

	err := core.WriteReport(&out, core.Report{State: "busy"})
	fmt.Println(errors.Is(err, core.ErrInvalid))
	// Output:
	// "\x1b]7501;state=working:progress=40:app=builder:title=Q29tcGlsaW5n\x1b\\"
	// true
}

// Parse a report seen in a terminal's output, as herdr-core does:
// terminated by BEL or ST, unknown keys ignored, title and message
// decoded from base64.
func ExampleParseReport() {
	r, err := core.ParseReport([]byte("\x1b]7501;state=blocked:kind=permission:msg=UnVuIG1ha2U/\x07"))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(r.State, r.Kind, r.Message)
	// Output: blocked permission Run make?
}

// Render a template file for an agent role: the front matter says how
// to start it, the body is its first message.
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

// Parse a template file as hc does. "ready: quiet" is for agents that
// do not report status.
func ExampleParseTemplate() {
	t, err := core.ParseTemplate("tester", []byte("---\ncommand: pi\nready: quiet\n---\nRun the tests.\n"))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%s: %q quiet=%t %q\n", t.Name, t.Command, t.ReadyWhenQuiet, t.Body)
	// Output: tester: "pi" quiet=true "Run the tests."
}

// Render a config.toml. Zero fields are left out, so hc's defaults
// apply; pointer fields set values whose zero is a setting of its own,
// such as turning notes off.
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

// Keep a list of terminals current from events. Events at or below the
// view's sequence number are already in it and are dropped.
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
