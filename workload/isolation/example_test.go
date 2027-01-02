package isolation_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

// A caller refuses to run a workload unless every guarantee holds. Here a
// platform reports all of them but one.
func ExampleReport_Check() {
	report := isolation.Report{Platform: "example 1", Support: isolation.Verified}
	for _, g := range isolation.Guarantees() {
		finding := isolation.Finding{
			Guarantee: g,
			Level:     isolation.Enforced,
			Evidence:  []isolation.Evidence{isolation.ByConfig, isolation.ByProbe},
		}
		if g == isolation.NoVsock {
			finding.Level = isolation.Unknown
			finding.Detail = "the control failed"
		}
		report.Findings = append(report.Findings, finding)
	}

	// The zero Profile demands everything.
	err := report.Check(isolation.Profile{})
	if refused, ok := errors.AsType[*isolation.RefusedError](err); ok {
		for _, p := range refused.Problems {
			fmt.Println(p.Guarantee, p.Reason)
		}
	}

	// A waiver names the guarantee and says why.
	profile := isolation.Profile{Waive: map[isolation.Guarantee]string{
		isolation.NoVsock: "bare metal without a hypervisor",
	}}
	fmt.Println(report.Check(profile))
	for _, w := range report.WithWaivers(profile).Waivers {
		fmt.Println("waived:", w.Guarantee, "-", w.Reason)
	}
	// Output:
	// host.no_vsock is unknown: the control failed
	// <nil>
	// waived: host.no_vsock - bare metal without a hypervisor
}

// A refusal encodes to JSON, for an API or a log.
func ExampleRefusedError() {
	err := &isolation.RefusedError{Platform: "example 1", Problems: []isolation.Problem{{
		Guarantee: isolation.NoHost,
		Reason:    "does not hold",
		Remedy:    "use a network without an address of the host",
	}}}
	data, _ := json.MarshalIndent(err, "", "  ")
	fmt.Println(string(data))
	fmt.Println(errors.Is(err, isolation.ErrRefused))
	// Output:
	// {
	//   "platform": "example 1",
	//   "problems": [
	//     {
	//       "guarantee": "network.no_host",
	//       "reason": "does not hold",
	//       "remedy": "use a network without an address of the host"
	//     }
	//   ]
	// }
	// true
}

// A platform checks size and checksum while it transfers an injected file.
func ExampleBlob_Transfer() {
	blob := isolation.Blob{
		Body:   io.NopCloser(strings.NewReader("tampered")),
		Size:   8,
		SHA256: sha256.Sum256([]byte("original")),
	}
	err := blob.Transfer(io.Discard)
	fmt.Println(errors.Is(err, isolation.ErrBlobMismatch))
	// Output: true
}

// A workload without a network needs a platform that can make one. The fake of
// isolationtest can, and runs nothing.
func ExampleNoNetworkPlatform() {
	ctx := context.Background()
	var platform isolation.Platform = isolationtest.NewFake()

	// There is no fallback: a platform without the interface, or a wrapper that
	// hides it, cannot run such a workload.
	offline, ok := platform.(isolation.NoNetworkPlatform)
	if !ok {
		fmt.Println("this platform cannot run a workload without a network")
		return
	}
	instance, err := offline.PrepareNoNetwork(ctx, isolation.Launch{
		ID: "job-1", Generation: 1, Image: isolationtest.FakeImage,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = instance.Close(ctx) }()

	// Check judges the report by its mode; compare the mode with what was asked.
	report := instance.Report()
	fmt.Println(report.NoNetwork, report.Check(isolation.Profile{}), len(report.Findings))
	// Output: true <nil> 12
}

// An instance that can be followed streams its output until the workload ends.
func ExampleLogFollower() {
	ctx := context.Background()
	platform := isolationtest.NewFake()
	instance, err := platform.Prepare(ctx, isolation.Launch{
		ID: "job-1", Generation: 1, Image: isolationtest.FakeImage,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = instance.Close(ctx) }()
	if err := instance.Start(ctx); err != nil {
		fmt.Println(err)
		return
	}
	// The fake writes what the test gives it, and ends when the test says so.
	if err := platform.Write("job-1", 1, "hello\n", ""); err != nil {
		fmt.Println(err)
		return
	}
	if err := platform.Exit("job-1", 1, 0); err != nil {
		fmt.Println(err)
		return
	}

	follower, ok := instance.(isolation.LogFollower)
	if !ok {
		fmt.Println("use Logs: this output cannot be followed")
		return
	}
	var stdout, stderr strings.Builder
	err = follower.FollowLogs(ctx, &stdout, &stderr)
	fmt.Print(stdout.String())
	fmt.Println(err)
	// Output:
	// hello
	// <nil>
}
