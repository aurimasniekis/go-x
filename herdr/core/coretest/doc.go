// Package coretest provides an in-memory herdr-core for testing code that
// uses package core, without hc, sockets or real programs: the httptest
// of core.
//
// [New] starts a [Core]; [Core.Client] connects a *core.Client to it over
// an in-process pipe that carries the real framed protocol, so the code
// under test runs exactly as against herdr-core. The fake keeps
// terminals: Run creates them (or the test calls [Core.Add]), and the
// test plays the program's side:
//
//	fake := coretest.New(t)
//	c := fake.Client(t.Context())
//	term := fake.Add(core.Terminal{Name: "agent"})
//	fake.SetStatus(term.Address, core.Status{State: core.StatusIdle})
//	fake.SetScreen(term.Address, "> ")
//	fake.OnInput(func(in coretest.Input) {
//		if in.Send != nil { // a turn: working, then idle again
//			fake.SetStatus(in.Terminal, core.Status{State: core.StatusWorking})
//			fake.SetStatus(in.Terminal, core.Status{State: core.StatusIdle})
//		}
//	})
//	res, err := c.Send(t.Context(), core.SendRequest{Terminal: "agent", Text: "hi", Wait: true})
//	// res.Wait.Turn == 1; fake.Sent("agent")[0].Text == "hi"
//
// What the fake does with each call:
//
//   - terminal.run, get, list, label, keep, rm and kill work on its
//     records; kill finishes the terminal with reason killed.
//   - terminal.read returns the text of [Core.SetScreen].
//   - terminal.send, keys and interrupt are recorded ([Core.Sent],
//     [Core.Keys], [Core.Interrupts]) and passed to [Core.OnInput] before
//     the fake answers. Send refuses a blocked program without Force and
//     honors If; Started and Wait follow the status the test sets.
//     Interrupt presses esc for a program that reports status, else
//     ctrl+c, and reports what the status is right after OnInput.
//   - terminal.wait waits on status, exit and output by herdr-core's
//     rules, for as long as its timeout (a check-in) or the call lasts;
//     waiting on children is not supported.
//   - terminal.attach paints the screen first ([Paint]), then sends what
//     [Core.Output] writes, with herdr-core's flow control: at most 256
//     KiB ahead of the reader, and a viewer more than the lag limit
//     behind ([WithLagLimit]) gets a fresh paint, announced by RESIZE
//     when it negotiated resize notifications. [Core.Repaint] forces
//     one. An active attach and Stream.Resize set the grid
//     ([Core.Resizes]); what viewers type is in [Core.Typed]. Size
//     control is not offered.
//   - events.subscribe gets a snapshot of the matching live terminals,
//     then every change the fake makes as events, with a missed
//     notification for a subscriber that falls behind. There are no
//     heartbeats and no documents.
//
// Every other method fails with core.KindUnknownMethod and is not listed
// in hello, so the Client's wrappers return core.ErrUnsupported.
// [Core.FailNext] makes the next call of a method fail. Times come from
// a fixed clock unless [WithClock] sets one.
//
// A Core is safe for concurrent use. Methods given an unknown terminal
// fail the test with t.Errorf, which is safe from any goroutine;
// [Core.Client] fails it with t.Fatalf, so call it from the test's
// goroutine.
package coretest
