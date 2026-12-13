package dist_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/dist"
)

func TestRunPrefetchesChannels(t *testing.T) {
	t.Parallel()
	e := newEnv(t, dist.WithRefresh(time.Hour))
	e.add("2.1.1", "2.1.2")
	e.srv.SetPointer("latest", "2.1.1")
	// "stable" has no pointer (a failing refresh must not stop the loop) and "beta" is not a channel.

	ctx, cancel := context.WithCancel(ctxT(t))
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.m.Run(ctx, "stable", "beta", "latest")
	}()
	wait := func() {
		t.Helper()
		if err := e.clk.AwaitWaiters(ctx, 1); err != nil { // Run sleeps until the next refresh
			t.Fatal(err)
		}
	}
	wait()
	if _, err := e.m.Ensure(ctx, "2.1.1"); err != nil { // joins or finds the prefetch
		t.Fatal(err)
	}
	if got := versions(e.m); !slices.Equal(got, []string{"2.1.1"}) {
		t.Fatalf("installed %v", got)
	}

	e.srv.SetPointer("latest", "2.1.2")
	e.clk.Advance(time.Hour)
	wait()
	if _, err := e.m.Ensure(ctx, "2.1.2"); err != nil {
		t.Fatal(err)
	}
	cancel()
	<-done
}
