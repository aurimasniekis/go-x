package isolation_test

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/aurimasniekis/go-x/workload/isolation"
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
