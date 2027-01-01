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
	for _, err := range []error{capErr, sweepErr, in.Logs(done, nil, nil), in.Close(done), in.Start(done)} {
		if err == nil {
			t.Error("a canceled context was accepted")
		}
	}
}
