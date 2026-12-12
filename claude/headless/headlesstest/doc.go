// Package headlesstest provides a fake claude program for testing code
// that uses package headless, without a real CLI, network or costs: the
// httptest of headless.
//
// The fake is the test binary itself. [Main], called first in TestMain,
// turns the process into the fake when it was started as one. [New]
// writes a [Script] next to a link named "claude" to the test binary;
// pass [Fake.Path] to headless.WithBinary. Each run of the fake plays the
// script from the start and records its arguments, environment and
// standard input, which [Fake.Calls] returns.
//
//	func TestMain(m *testing.M) {
//		headlesstest.Main()
//		os.Exit(m.Run())
//	}
//
//	func TestAsk(t *testing.T) {
//		fake, err := headlesstest.New(headlesstest.Script{headlesstest.Serve()})
//		if err != nil {
//			t.Fatal(err)
//		}
//		defer fake.Close()
//		client := headless.New(headless.WithBinary(fake.Path()))
//		res, err := client.Run(t.Context(), "hi") // res.Result == "echo: hi"
//	}
//
// A script is a list of steps run in order: [Handshake] answers the
// initialize request every session starts with, [Expect] reads the next
// line of input and checks its type, [Emit] writes output lines (built
// with [Init], [Assistant], [Result] and [ErrorResult], or by hand),
// [Respond] and [Request] speak the control protocol, and [WaitEOF],
// [Exit], [Hang] and friends end the run. [Serve] is a whole echo server.
// A step that fails writes "headlesstest: ..." to standard error and
// exits with status 97, so the test sees an *headless.ExitError.
//
// The fake runs on Unix only, like hostexec's local programs.
package headlesstest
