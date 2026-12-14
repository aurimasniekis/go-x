package dist_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/dist"
	"github.com/aurimasniekis/go-x/claude/dist/disttest"
	"github.com/aurimasniekis/go-x/clock"
)

var epoch = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// env is a fake release host, a fake clock and a manager on a temporary cache.
type env struct {
	srv *disttest.Server
	clk *clock.Fake
	dir string
	m   *dist.Manager
}

func newEnv(t *testing.T, opts ...dist.Option) *env {
	t.Helper()
	e := &env{srv: disttest.New(t), clk: clock.NewFake(epoch), dir: t.TempDir()}
	e.m = e.srv.Manager(t, e.dir, append([]dist.Option{dist.WithClock(e.clk)}, opts...)...)
	return e
}

// add publishes versions with stub binaries.
func (e *env) add(versions ...string) {
	for _, v := range versions {
		e.srv.Add(v, disttest.StubBinary(v))
	}
}

// install publishes and installs versions.
func (e *env) install(t *testing.T, versions ...string) {
	t.Helper()
	e.add(versions...)
	for _, v := range versions {
		if _, err := e.m.Ensure(t.Context(), dist.Version(v)); err != nil {
			t.Fatal(err)
		}
	}
}

func (e *env) binary(v string) string { return filepath.Join(e.dir, v, dist.BinaryName) }

// versions lists the installed versions, newest first.
func versions(m *dist.Manager) []string {
	var out []string
	for _, i := range m.Installed() {
		out = append(out, string(i.Version))
	}
	return out
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ctxT is the test's context.
func ctxT(t *testing.T) context.Context { t.Helper(); return t.Context() }
