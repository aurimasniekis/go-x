package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	workloads "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

// offlinePlatform notes what the Runner asks it to run without a network. It
// embeds the fake, so the methods for workloads without one are its own.
type offlinePlatform struct {
	*isolationtest.Fake
	launched chan isolation.Launch
}

func (p offlinePlatform) PrepareNoNetwork(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	p.launched <- l
	return p.Fake.PrepareNoNetwork(ctx, l)
}

// offline runs runOffline on the fake and returns once the container writes
// what the test gives it. The result of runOffline arrives on the channel.
func offline(ctx context.Context, t *testing.T, cfg Config) (*isolationtest.Fake, isolation.Launch, *logs, <-chan error) {
	t.Helper()
	p := offlinePlatform{isolationtest.NewFake(), make(chan isolation.Launch, 1)}
	inMemory(p, nil)(&cfg)
	out := &logs{}
	result := make(chan error, 1)
	done := make(chan struct{})
	// A test that fails early must not leave it writing its files.
	t.Cleanup(func() { <-done })
	go func() {
		defer close(done)
		result <- runOffline(ctx, cfg, out)
	}()
	var launch isolation.Launch
	select {
	case launch = <-p.launched:
	case err := <-result:
		t.Fatalf("ended before it started: %v", err)
	case <-timeout(t).Done():
		t.Fatal("nothing was prepared")
	}
	// Writing fails until the workload has been started.
	eventuallyNil(t, func() error { return p.Write(launch.ID, launch.Generation, "working\n", "") })
	return p.Fake, launch, out, result
}

func eventuallyNil(t *testing.T, do func() error) {
	t.Helper()
	for ctx := timeout(t); ; {
		err := do()
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal(err)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func returned(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-timeout(t).Done():
		t.Fatal("runOffline does not return")
		return nil
	}
}

func TestOfflineContainer(t *testing.T) {
	t.Parallel()
	out := t.TempDir() + "/out"
	fake, launch, written, result := offline(t.Context(), t, Config{Out: out})
	if launch.Ports != nil || launch.DNS || launch.GatewayToken != nil || launch.User != "65534" ||
		!slices.Equal(launch.Command, []string{"bash", "-c", offlineScript}) || len(launch.Profile.Waive) != 0 {
		t.Errorf("launched %+v", launch)
	}
	// The output is there while the container still runs.
	eventuallyNil(t, func() error {
		if !strings.Contains(written.String(), "working") {
			return errors.New("no output yet")
		}
		return nil
	})
	// A second one with the same directory would remove this one's container.
	second := Config{Out: out}
	inMemory(fake, nil)(&second)
	if err := runOffline(timeout(t), second, &logs{}); err == nil || !strings.Contains(err.Error(), "another program") {
		t.Errorf("a second run on one directory: %v", err)
	}
	if err := fake.Write(launch.ID, launch.Generation, "", "to stderr\n"); err != nil {
		t.Fatal(err)
	}
	if err := fake.Exit(launch.ID, launch.Generation, 0); err != nil {
		t.Fatal(err)
	}
	if err := returned(t, result); err != nil {
		t.Fatal(err)
	}
	if got := written.String(); got != "working\nto stderr\n" {
		t.Errorf("output %q", got)
	}
	if left := objects(t, fake); left != 0 {
		t.Errorf("%d objects are left", left)
	}
}

func TestOfflineContainerThatFailsOrIsInterrupted(t *testing.T) {
	t.Parallel()
	t.Run("exit code", func(t *testing.T) {
		t.Parallel()
		fake, launch, _, result := offline(t.Context(), t, Config{Out: t.TempDir() + "/out"})
		if err := fake.Exit(launch.ID, launch.Generation, 3); err != nil {
			t.Fatal(err)
		}
		if err := returned(t, result); !errors.Is(err, errExit) || !strings.Contains(err.Error(), "3") {
			t.Errorf("runOffline = %v", err)
		}
		if left := objects(t, fake); left != 0 {
			t.Errorf("%d objects are left", left)
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		fake, _, _, result := offline(ctx, t, Config{Out: t.TempDir() + "/out"})
		cancel()
		if err := returned(t, result); !errors.Is(err, context.Canceled) {
			t.Errorf("runOffline = %v", err)
		}
		if left := objects(t, fake); left != 0 {
			t.Errorf("%d objects are left", left)
		}
	})
}

// A platform that cannot run a workload without a network is not asked for one
// with a network instead. This goes through run, as -docker -no-network does.
func TestOfflineNeedsAPlatformThatCan(t *testing.T) {
	t.Parallel()
	fake := isolationtest.NewFake()
	cfg := Config{Out: t.TempDir() + "/out", NoNetwork: true}
	inMemory(fake.Basic(), nil)(&cfg)
	if err := run(timeout(t), cfg); !errors.Is(err, workloads.ErrUnsupported) {
		t.Errorf("run = %v, want ErrUnsupported", err)
	}
	if left := objects(t, fake); left != 0 {
		t.Errorf("%d objects are left", left)
	}
}

// It runs beside a node that serves from the same directory.
func TestOfflineBesideTheNode(t *testing.T) {
	t.Parallel()
	n, _ := start(t, inMemory(isolationtest.NewFake(), nil))
	fake, launch, _, result := offline(t.Context(), t, Config{Out: n.cfg.Out})
	if err := fake.Exit(launch.ID, launch.Generation, 0); err != nil {
		t.Fatal(err)
	}
	if err := returned(t, result); err != nil {
		t.Fatal(err)
	}
}
