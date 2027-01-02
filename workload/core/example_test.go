package workload_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/pki/trust"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	workload "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

// exampleAccess stands in for the application's Access, which talks to its
// identity store, its gateway and its CA.
type exampleAccess struct{}

func (exampleAccess) Grant(_ context.Context, s workload.Start) (workload.Grant, error) {
	for _, name := range s.Spec.Policies {
		if name != "package-registry" {
			return workload.Grant{}, fmt.Errorf("%w: %q", workload.ErrUnknownPolicy, name)
		}
	}
	roots, err := trust.ParsePEM([]byte(exampleRoot))
	if err != nil {
		return workload.Grant{}, err
	}
	// Confirm only what the gateway really serves: a port that is left out
	// fails the start.
	var ports []uint16
	for _, port := range s.Spec.Gateway.Ports {
		if port == 8443 {
			ports = append(ports, port)
		}
	}
	var revoked atomic.Bool
	return workload.Grant{
		Ports: ports,
		Token: "the token of this workload", Roots: roots, ProxyURL: "http://proxy.internal:3128",
		Revoke: func(context.Context) error {
			revoked.Store(true)
			fmt.Println("revoked")
			return nil
		},
		Expires: time.Now().Add(15 * time.Minute),
		// A store does the check and the renewal in one atomic step.
		Renew: func(context.Context) (string, time.Time, error) {
			if revoked.Load() {
				return "", time.Time{}, errors.New("the grant was revoked")
			}
			return "the token of this workload", time.Now().Add(15 * time.Minute), nil
		},
	}, nil
}

// A certificate that is only good for examples.
const exampleRoot = `-----BEGIN CERTIFICATE-----
MIIBZDCCAQqgAwIBAgIUZCkdVds8Yv/XnKMOAYIF8FMz3zYwCgYIKoZIzj0EAwIw
FzEVMBMGA1UEAwwMZXhhbXBsZSByb290MCAXDTI3MDEwMjAzNDAxOVoYDzIxMjYx
MjA5MDM0MDE5WjAXMRUwEwYDVQQDDAxleGFtcGxlIHJvb3QwWTATBgcqhkjOPQIB
BggqhkjOPQMBBwNCAATJZ3gv2LxRofzXZRdqIzmih45a8D+jAAPJbPDMLXkKKLwz
bdXuP668Nvg0HM3z60EVXzOWns3ikWFQi56USwxUozIwMDAdBgNVHQ4EFgQUPk/D
ZcbTAOJzvRh8/RmFhryBPC0wDwYDVR0TAQH/BAUwAwEB/zAKBggqhkjOPQQDAgNI
ADBFAiEA7XO3OC4Nd/lRgMKF4TrCpZFBpb+3RwBHoMYVYrzw4w4CIHhCZTT3iSjp
tJ17V0eRk7OtcEs0msL1Sx1fWNqMNb2D
-----END CERTIFICATE-----`

// exampleBinaries stands in for the helper binary. An application builds it
// with cmd/bootstrapbuild of workload/bootstrap and reads it with
// bootstrap.FromFS.
type exampleBinaries struct{}

func (exampleBinaries) Resolve(_ context.Context, t bootstrap.Target) (bootstrap.Artifact, error) {
	content := []byte("a program")
	return bootstrap.Artifact{
		Target: t, Size: int64(len(content)), SHA256: sha256.Sum256(content),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(content)), nil },
	}, nil
}

// An image is all that a Spec needs. The platform here is a fake that isolates
// nothing; on an engine it is docker.New of workload/docker.
func Example() {
	platform := isolationtest.NewFake()
	runner, err := workload.New(platform, exampleBinaries{}, exampleAccess{})
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	w, err := runner.Start(ctx, workload.Spec{ID: "build-42", Image: isolationtest.FakeImage})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() {
		// Revokes the grant, then removes the container.
		if err := w.Close(ctx); err != nil {
			fmt.Println(err)
		}
	}()

	// A real workload ends by itself.
	if err := platform.Exit(w.ID(), w.Generation(), 0); err != nil {
		fmt.Println(err)
		return
	}
	code, err := w.Wait(ctx)
	fmt.Println(code, err)
	// Unordered output:
	// 0 <nil>
	// revoked
}

// A Spec can name policies and demand more than the operator does, never less.
func ExampleRunner_Start() {
	runner, err := workload.New(isolationtest.NewFake(), exampleBinaries{}, exampleAccess{},
		// Stated once, by the operator, for every workload.
		workload.WithProfile(isolation.Profile{Waive: map[isolation.Guarantee]string{
			isolation.NoHost: "rp_filter is set on the hosts of our engines",
		}}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	_, err = runner.Start(context.Background(), workload.Spec{
		Image: isolationtest.FakeImage,
		Isolation: workload.Isolation{Profile: isolation.Profile{Waive: map[isolation.Guarantee]string{
			isolation.NoRouting: "the author would like it",
		}}},
	})
	fmt.Println(errors.Is(err, workload.ErrWidens))
	_, err = runner.Start(context.Background(), workload.Spec{
		Image: isolationtest.FakeImage, Policies: []string{"everything"},
	})
	fmt.Println(errors.Is(err, workload.ErrUnknownPolicy))
	// Output:
	// true
	// true
}

// A workload without a network reaches nothing, not even the gateway: the
// Access is not asked.
func ExampleRunner_Start_noNetwork() {
	runner, err := workload.New(isolationtest.NewFake(), exampleBinaries{}, exampleAccess{})
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	w, err := runner.Start(ctx, workload.Spec{
		Image:     isolationtest.FakeImage,
		Isolation: workload.Isolation{Network: workload.NoNetwork},
	})
	if errors.Is(err, workload.ErrUnsupported) {
		fmt.Println("this platform cannot do without a network")
		return
	}
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(w.Report().NoNetwork)
	fmt.Println(w.Close(ctx))
	// Output:
	// true
	// <nil>
}

// Extra gateway ports are for TLS or HTTP on another port than 443 or 80. The
// Access has to confirm each one.
func ExampleRunner_Start_ports() {
	runner, err := workload.New(isolationtest.NewFake(), exampleBinaries{}, exampleAccess{})
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	w, err := runner.Start(ctx, workload.Spec{
		Image: isolationtest.FakeImage, Gateway: workload.Gateway{Ports: []uint16{8443}},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = w.Close(ctx) }()
	// This Access does not serve port 22.
	_, err = runner.Start(ctx, workload.Spec{
		Image: isolationtest.FakeImage, Gateway: workload.Gateway{Ports: []uint16{22}},
	})
	fmt.Println(errors.Is(err, workload.ErrInvalidGrant))
	// Output:
	// revoked
	// true
	// revoked
}

// FollowLogs writes the output as it comes and returns when the workload has
// ended.
func ExampleWorkload_FollowLogs() {
	platform := isolationtest.NewFake()
	runner, err := workload.New(platform, exampleBinaries{}, exampleAccess{})
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	w, err := runner.Start(ctx, workload.Spec{
		Image: isolationtest.FakeImage, Isolation: workload.Isolation{Network: workload.NoNetwork},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = w.Close(ctx) }()
	// What a real workload would write before it ends.
	if err := platform.Write(w.ID(), w.Generation(), "built\n", ""); err != nil {
		fmt.Println(err)
		return
	}
	if err := platform.Exit(w.ID(), w.Generation(), 0); err != nil {
		fmt.Println(err)
		return
	}
	var stdout, stderr bytes.Buffer
	err = w.FollowLogs(ctx, &stdout, &stderr)
	if errors.Is(err, workload.ErrUnsupported) {
		err = w.Logs(ctx, &stdout, &stderr) // what there is so far
	}
	fmt.Print(stdout.String())
	fmt.Println(err)
	// Output:
	// built
	// <nil>
}

// Validate tries the platform without granting anything, for example when the
// application starts.
func ExampleRunner_Validate() {
	runner, err := workload.New(isolationtest.NewFake(), exampleBinaries{}, exampleAccess{})
	if err != nil {
		fmt.Println(err)
		return
	}
	report, err := runner.Validate(context.Background(), workload.Spec{Image: isolationtest.FakeImage})
	if refused, ok := errors.AsType[*isolation.RefusedError](err); ok {
		for _, p := range refused.Problems {
			fmt.Println(p.Guarantee, p.Reason, p.Remedy)
		}
		return
	}
	fmt.Println(err, len(report.Findings) == len(isolation.Guarantees()))
	// Output: <nil> true
}

// Revoke ends a workload's access and keeps the container, so that its output
// can still be read.
func ExampleWorkload_Revoke() {
	runner, err := workload.New(isolationtest.NewFake(), exampleBinaries{}, exampleAccess{})
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	w, err := runner.Start(ctx, workload.Spec{Image: isolationtest.FakeImage})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = w.Close(ctx) }()
	if err := w.Revoke(ctx); err != nil {
		fmt.Println(err)
		return
	}
	var stdout, stderr bytes.Buffer
	fmt.Println(w.Logs(ctx, &stdout, &stderr))
	// Output:
	// revoked
	// <nil>
}

// Sweep removes what a process left that ended without closing its workloads.
func ExampleRunner_Sweep() {
	runner, err := workload.New(isolationtest.NewFake(), exampleBinaries{}, exampleAccess{})
	if err != nil {
		fmt.Println(err)
		return
	}
	// From the application's own store.
	stillWanted := map[string]int64{}
	removed, err := runner.Sweep(context.Background(), func(id string, generation int64) bool {
		return stillWanted[id] == generation
	})
	fmt.Println(removed, err)
	// Output: 0 <nil>
}
