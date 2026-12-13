package interactive_test

import (
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
)

// TestMain lets the test binary play the host application's own program for
// the self shim: started with shimEnv set, it calls LaunchShim like a real
// application's main would.
func TestMain(m *testing.M) {
	if os.Getenv(shimEnv) == "1" {
		// args: <file> -- command...
		err := interactive.LaunchShim(os.Args[1], os.Args[3:])
		_, _ = os.Stderr.WriteString("shim: " + err.Error() + "\n")
		os.Exit(97)
	}
	os.Exit(m.Run())
}

// time1ms is a short interval for loops that look at the fake.
const time1ms = time.Millisecond

const shimEnv = "INTERACTIVE_TEST_SHIM"

// rig is a fake core with one Claude Code terminal named "agent".
type rig struct {
	fake *coretest.Core
	c    *core.Client
	cl   *interactive.Client
	sess *interactive.Session
	addr string
}

func newRig(t *testing.T, fopts []coretest.Option, opts ...interactive.Option) *rig {
	t.Helper()
	fake := coretest.New(t, fopts...)
	c := fake.Client(t.Context())
	opts = append([]interactive.Option{interactive.WithPollInterval(time.Millisecond)}, opts...)
	cl := interactive.New(c, opts...)
	term := fake.Add(core.Terminal{
		Name: "agent", Cwd: "/work/project", Cols: 100, Rows: 30,
		Labels: map[string]string{interactive.LabelSession: "11111111-2222-4333-8444-555555555555"},
	})
	sess, err := cl.Adopt(t.Context(), "agent")
	if err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	return &rig{fake: fake, c: c, cl: cl, sess: sess, addr: term.Address}
}

func (r *rig) status(s core.StatusState) { r.fake.SetStatus("agent", core.Status{State: s}) }

// eventually polls cond until it holds or the test's deadline nears; it is
// for effects of one-way frames (resize, typed bytes) the fake applies on
// its own goroutine.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}
