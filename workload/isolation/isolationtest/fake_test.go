package isolationtest_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

// A Sweep that removes an instance while it is being prepared leaves nothing.
func TestFakeSweptWhilePreparing(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := isolationtest.NewFake()
	_, err := f.Prepare(ctx, isolation.Launch{
		ID: "job", Generation: 1, Image: isolationtest.FakeImage,
		Inject: []isolation.Injection{{
			Path: "/f",
			Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
				if _, err := f.Sweep(ctx, func(string, int64) bool { return false }); err != nil {
					return isolation.Blob{}, err
				}
				return isolation.Blob{Body: io.NopCloser(strings.NewReader("")), SHA256: sha256.Sum256(nil)}, nil
			},
		}},
	})
	if err == nil {
		t.Error("Prepare succeeded although the instance was swept")
	}
	if all, _ := f.Objects(ctx); len(all) != 0 {
		t.Errorf("left %v", all)
	}
}

// A Prepare that fails after its instance was swept leaves a newer one of the
// same generation alone.
func TestFakeSweptAndPreparedAgain(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := isolationtest.NewFake()
	launch := isolation.Launch{ID: "job", Generation: 1, Image: isolationtest.FakeImage}
	var newer isolation.Instance
	old := launch
	old.Inject = []isolation.Injection{{
		Path: "/f",
		Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
			if _, err := f.Sweep(ctx, func(string, int64) bool { return false }); err != nil {
				return isolation.Blob{}, err
			}
			var err error
			newer, err = f.Prepare(ctx, launch)
			if err != nil {
				return isolation.Blob{}, err
			}
			return isolation.Blob{Body: io.NopCloser(strings.NewReader("")), SHA256: sha256.Sum256(nil)}, nil
		},
	}}
	if _, err := f.Prepare(ctx, old); err == nil {
		t.Fatal("Prepare succeeded although the instance was swept")
	}
	if all, _ := f.Objects(ctx); len(all) != 3 {
		t.Errorf("the newer instance has %v, want three objects", all)
	}
	if err := newer.Start(ctx); err != nil {
		t.Error(err)
	}
}

func TestFake(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := isolationtest.NewFake()
	launch := isolation.Launch{ID: "job", Generation: 1, Image: isolationtest.FakeImage}
	for _, err := range []error{f.Exit("job", 1, 0), f.Change("job", 1), f.Break("job", 1)} {
		if err == nil {
			t.Error("an unknown workload was accepted")
		}
	}
	if _, err := f.Prepare(ctx, isolation.Launch{ID: "job", Image: "absent"}); err == nil {
		t.Error("an unknown image was accepted")
	}

	in, err := f.Prepare(ctx, launch)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := in.Start(ctx); err == nil {
		t.Error("started twice")
	}
	if s, _ := f.Workload(ctx, "job", 1); !s.Running {
		t.Error("a refused second Start stopped the workload")
	}
	if err := in.Logs(ctx, nil, nil); err != nil {
		t.Error(err)
	}

	if _, err := f.Sweep(ctx, nil); err == nil {
		t.Error("a nil keep was accepted")
	}

	done, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := in.Wait(done); !errors.Is(err, context.Canceled) {
		t.Errorf("Wait = %v", err)
	}
	_, capErr := f.Capabilities(done)
	_, sweepErr := f.Sweep(done, nil)
	for _, err := range []error{capErr, sweepErr, in.Logs(done, nil, nil), in.Start(done)} {
		if err == nil {
			t.Error("a canceled context was accepted")
		}
	}
	if err := in.Close(done); err != nil {
		t.Errorf("Close with a canceled context = %v", err)
	}
	if all, _ := f.Objects(ctx); len(all) != 0 {
		t.Errorf("Close with a canceled context left %v", all)
	}
	if s, _ := f.Workload(ctx, "job", 1); s.Running {
		t.Error("the workload runs after Close with a canceled context")
	}
}

// A workload that the fake is cut off from runs on until it can be reached.
func TestFakeDisconnect(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := isolationtest.NewFake()
	if err := f.Disconnect("job", 1); err == nil {
		t.Error("an unknown workload was accepted")
	}
	in, err := f.Prepare(ctx, isolation.Launch{ID: "job", Generation: 1, Image: isolationtest.FakeImage})
	if err != nil {
		t.Fatal(err)
	}
	if err := in.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.Disconnect("job", 1); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{f.Disconnect("job", 1), f.Break("job", 1)} {
		if err == nil {
			t.Error("a broken workload was broken again")
		}
	}
	<-in.Broken()
	_, err = in.Wait(ctx)
	if !errors.Is(err, isolation.ErrBroken) || !errors.Is(err, isolation.ErrStopUnconfirmed) {
		t.Errorf("Wait = %v", err)
	}
	if err := in.Close(ctx); err == nil {
		t.Error("Close succeeded on a workload that cannot be reached")
	}
	if n, err := f.Sweep(ctx, func(string, int64) bool { return false }); err == nil || n != 0 {
		t.Errorf("Sweep = %d, %v", n, err)
	}
	if s, _ := f.Workload(ctx, "job", 1); !s.Running {
		t.Error("the workload stopped although nothing reached it")
	}

	f.Reconnect("job", 1)
	f.Reconnect("absent", 1)
	if n, err := f.Sweep(ctx, func(string, int64) bool { return false }); err != nil || n != 1 {
		t.Errorf("Sweep = %d, %v", n, err)
	}
	if s, _ := f.Workload(ctx, "job", 1); s.Running {
		t.Error("the workload runs after Sweep")
	}
}

// A Sweep that waits in keep while Prepare finishes removes everything of the
// generation, also what appeared after Sweep listed the objects.
func TestFakeSweepOvertakesPrepare(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := isolationtest.NewFake()
	asked, answer := make(chan struct{}), make(chan struct{})
	swept := make(chan error, 1)
	in, err := f.Prepare(ctx, isolation.Launch{
		ID: "job", Generation: 1, Image: isolationtest.FakeImage,
		Inject: []isolation.Injection{{
			Path: "/f",
			Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
				go func() {
					_, err := f.Sweep(ctx, func(string, int64) bool {
						close(asked)
						<-answer
						return false
					})
					swept <- err
				}()
				<-asked
				return isolation.Blob{Body: io.NopCloser(strings.NewReader("")), SHA256: sha256.Sum256(nil)}, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	close(answer)
	if err := <-swept; err != nil {
		t.Fatal(err)
	}
	if err := in.Start(ctx); err == nil {
		t.Error("a swept instance started")
	}
	if err := in.Close(ctx); err != nil {
		t.Error(err)
	}
	if all, _ := f.Objects(ctx); len(all) != 0 {
		t.Errorf("left %v", all)
	}
}

var errWriter = errors.New("writer failed")

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errWriter }

// Following ends with an error when a writer fails or the workload is cut off,
// and with nil when Close stops the workload.
func TestFakeFollowLogs(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	f := isolationtest.NewFake()
	start := func(id string) (isolation.Instance, isolation.LogFollower) {
		in, err := f.Prepare(ctx, isolation.Launch{ID: id, Generation: 1, Image: isolationtest.FakeImage})
		if err != nil {
			t.Fatal(err)
		}
		if err := in.Start(ctx); err != nil {
			t.Fatal(err)
		}
		follower, ok := in.(isolation.LogFollower)
		if !ok {
			t.Fatal("the instance cannot be followed")
		}
		return in, follower
	}

	if err := f.Write("absent", 1, "x", ""); err == nil {
		t.Error("an unknown workload wrote")
	}

	in, follower := start("writer")
	if err := f.Write("writer", 1, "", "oops\n"); err != nil {
		t.Fatal(err)
	}
	if err := follower.FollowLogs(ctx, io.Discard, failingWriter{}); !errors.Is(err, errWriter) {
		t.Errorf("FollowLogs with a failing writer = %v", err)
	}
	if err := in.Logs(ctx, io.Discard, failingWriter{}); !errors.Is(err, errWriter) {
		t.Errorf("Logs with a failing writer = %v", err)
	}
	if err := in.Close(ctx); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	if err := follower.FollowLogs(ctx, io.Discard, &stderr); err != nil || stderr.String() != "oops\n" {
		t.Errorf("FollowLogs after Close = %q, %v", stderr.String(), err)
	}

	_, follower = start("lost")
	if err := f.Disconnect("lost", 1); err != nil {
		t.Fatal(err)
	}
	if err := follower.FollowLogs(ctx, io.Discard, io.Discard); err == nil {
		t.Error("FollowLogs succeeded on a workload that cannot be reached")
	}
}
