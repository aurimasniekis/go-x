package headless_test

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

// fake creates a fake claude playing s and a Client that runs it.
func fake(t *testing.T, s headlesstest.Script, opts ...headless.Option) (*headlesstest.Fake, *headless.Client) {
	t.Helper()
	f, err := headlesstest.New(s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	base := []headless.Option{headless.WithBinary(f.Path()), headless.WithShutdownGrace(200 * time.Millisecond)}
	return f, headless.New(append(base, opts...)...)
}

// calls returns the runs of f.
func calls(t *testing.T, f *headlesstest.Fake) []headlesstest.Call {
	t.Helper()
	c, err := f.Calls()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// stdinHas reports whether a line of standard input contains every part.
func stdinHas(c headlesstest.Call, parts ...string) bool {
	for _, line := range c.Stdin {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(line, p)
		}
		if ok {
			return true
		}
	}
	return false
}

// turn is the script of one successful turn answering text.
func turn(text string) headlesstest.Script {
	return headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(headlesstest.SessionID), headlesstest.Assistant(text), headlesstest.Result(text)),
		headlesstest.WaitEOF(),
	}
}
