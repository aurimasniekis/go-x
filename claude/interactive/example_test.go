package interactive_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/dialog"
	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
	"github.com/aurimasniekis/go-x/term/recording"
)

// exampleT stands in for the *testing.T a test passes to coretest.New: the
// fake uses only Helper, Cleanup, Errorf and Fatalf. done runs the cleanups,
// as the test's end would. In a real program, dial the core with core.Dial.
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

// playClaude plays Claude Code in the fake core: each message is a turn.
func playClaude(fake *coretest.Core) {
	fake.OnRun(func(t core.Terminal) {
		fake.SetStatus(t.Address, core.Status{State: core.StatusIdle})
	})
	fake.OnInput(func(in coretest.Input) {
		if in.Send != nil {
			// The turn runs after the message was taken, as it does in
			// Claude Code: Send has returned by then.
			go func() {
				fake.SetStatus(in.Terminal, core.Status{State: core.StatusWorking})
				fake.SetStatus(in.Terminal, core.Status{State: core.StatusIdle})
			}()
		}
	})
}

// Start Claude Code in a terminal, wait until it takes input, send it a
// message through the idle gate and wait for the turn to end. Secrets in the
// launch never reach the core: see ExampleClient_Start_secrets.
func Example() {
	t := &exampleT{}
	defer t.done()
	ctx := context.Background()
	fake := coretest.New(t)
	playClaude(fake)

	cl := interactive.New(fake.Client(ctx)) // in a program: core.Dial(ctx)
	s, err := cl.Start(ctx, interactive.Spec{Name: "dev", Cwd: "/work", NoParent: true})
	if err != nil {
		fmt.Println("start:", err)
		return
	}
	if _, err := s.Wait(ctx, interactive.PhaseIdle); err != nil {
		fmt.Println("wait:", err)
		return
	}
	sent, err := s.Send(ctx, "run the tests", interactive.GateIdle)
	if err != nil {
		fmt.Println("send:", err)
		return
	}
	// The turn has not started when Send returns, so wait for the turn after
	// the one Send saw; Wait would return the idle state from before it.
	st, err := s.WaitTurn(ctx, sent.Turn, interactive.PhaseIdle)
	fmt.Println(st, err, fake.Sent("dev")[0].Text)
	// Output: idle <nil> run the tests
}

// A busy session refuses a message at the default gate with a *GateError,
// and takes it, queued behind the turn, at GateQueued.
func ExampleSession_Send() {
	t := &exampleT{}
	defer t.done()
	ctx := context.Background()
	fake := coretest.New(t)
	fake.Add(core.Terminal{Name: "dev"})
	fake.SetStatus("dev", core.Status{State: core.StatusWorking})

	s, _ := interactive.New(fake.Client(ctx)).Adopt(ctx, "dev")
	_, err := s.Send(ctx, "also fix the typo", interactive.GateIdle)
	var ge *interactive.GateError
	fmt.Println(errors.As(err, &ge), ge.State)
	_, err = s.Send(ctx, "also fix the typo", interactive.GateQueued)
	fmt.Println(err)
	// Output:
	// true working
	// <nil>
}

// The launch of a claude/settings profile carries secrets in SecretEnv. They
// are written to a private file that the shim deletes before it starts
// Claude Code: the core only sees the file's name.
func ExampleClient_Start_secrets() {
	t := &exampleT{}
	defer t.done()
	ctx := context.Background()
	fake := coretest.New(t)

	cl := interactive.New(fake.Client(ctx), interactive.WithBinary("claude"))
	_, err := cl.Start(ctx, interactive.Spec{
		Name:      "dev",
		SessionID: "0d9a1c52-6f1b-4d50-9d4f-2f5f1d7f9c11",
		Launch: settings.Launch{
			Args:      []string{"--model", "sonnet"},
			SecretEnv: map[string]string{"ANTHROPIC_API_KEY": "sk-not-a-real-key"},
		},
	})
	if err != nil {
		fmt.Println("start:", err)
		return
	}
	term, _ := fake.Terminal("dev")
	fmt.Println(term.Argv[:2])
	fmt.Println(strings.Contains(strings.Join(term.Argv, " "), "sk-not-a-real-key"))
	// Output:
	// [/bin/sh -c]
	// false
}

// Watch reports the dialogs on a session's screen and, only for the entries
// named in WithAutoAnswer, answers them. Permission prompts are never
// answered.
func ExampleSession_Watch() {
	t := &exampleT{}
	defer t.done()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := coretest.New(t)
	fake.Add(core.Terminal{Name: "dev"})
	fake.SetScreen("dev", `────────────────────────────────────────
 Code Mode (experimental)

 Claude writes and runs code to call its tools.

 ❯ No, start without it
   Yes, turn on Code Mode

 Enter to confirm · Esc to start without it
`)
	answered := make(chan []string, 1)
	fake.OnInput(func(in coretest.Input) { answered <- in.Keys })

	s, _ := interactive.New(fake.Client(ctx)).Adopt(ctx, "dev")
	go func() {
		_ = s.Watch(ctx,
			interactive.WithDialogContext(dialog.Context{Version: "2.1.336"}),
			interactive.WithAutoAnswer(dialog.IDCodeModeOptIn),
			interactive.OnDialog(func(r dialog.Result) { fmt.Println(r.Kind, r.ID, r.Choice) }),
		)
	}()
	fmt.Println(<-answered)
	// Output:
	// known code_mode_optin no
	// [enter]
}

// Record writes the terminal's output to a recording.Writer, with size and
// gap records, and a close record when the program ends. Read it back with
// the recording package, or export it as asciicast.
func ExampleSession_Record() {
	t := &exampleT{}
	defer t.done()
	ctx := context.Background()
	fake := coretest.New(t)
	fake.Add(core.Terminal{Name: "dev", Cols: 80, Rows: 24})
	fake.SetScreen("dev", "$ ")

	dir, _ := os.MkdirTemp("", "rec")
	defer func() { _ = os.RemoveAll(dir) }()
	w, err := recording.Open(dir)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = w.Close() }()

	var hub recording.Hub
	live := hub.Subscribe("dev", 0)
	s, _ := interactive.New(fake.Client(ctx)).Adopt(ctx, "dev")
	done := make(chan error, 1)
	go func() { done <- s.Record(ctx, w, interactive.RecordTo(&hub, "dev")) }()
	for rec := range live.C { // open, then the first paint
		if rec.Kind == recording.KindOutput {
			break
		}
	}
	fake.Finish("dev", core.TerminalEnd{Reason: core.ReasonExited})
	fmt.Println(<-done)

	res, _ := recording.Read(os.DirFS(dir), 0)
	for i := range res.Records {
		fmt.Println(res.Records[i].Seq, res.Records[i].Kind)
	}
	// Output:
	// <nil>
	// 1 open
	// 2 o
	// 3 close
}
