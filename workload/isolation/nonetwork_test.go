package isolation_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

var gatewayGuarantees = []isolation.Guarantee{
	isolation.NoRouting, isolation.GatewayReachable, isolation.ArrivalIdentity,
}

// offline is a report of a workload without a network: everything enforced but
// the guarantees about a gateway, which it does not mention.
func offline() isolation.Report {
	r := isolation.Report{Platform: "test", Support: isolation.Unverified, NoNetwork: true}
	for _, g := range isolation.Guarantees() {
		if !slices.Contains(gatewayGuarantees, g) {
			r.Findings = append(r.Findings, isolation.Finding{
				Guarantee: g, Level: isolation.Enforced, Evidence: []isolation.Evidence{isolation.ByConfig},
			})
		}
	}
	return r
}

// refusedFor returns the guarantees that a refusal names.
func refusedFor(t *testing.T, err error) []isolation.Guarantee {
	t.Helper()
	if err == nil {
		return nil
	}
	refused, ok := errors.AsType[*isolation.RefusedError](err)
	if !ok {
		t.Fatalf("error = %v, want a refusal", err)
	}
	var names []isolation.Guarantee
	for _, p := range refused.Problems {
		names = append(names, p.Guarantee)
	}
	return names
}

func TestCheckNoNetwork(t *testing.T) {
	t.Parallel()

	finding := func(g isolation.Guarantee, level isolation.Level) func(*isolation.Report) {
		return func(r *isolation.Report) {
			r.Findings = append(r.Findings, isolation.Finding{
				Guarantee: g, Level: level, Evidence: []isolation.Evidence{isolation.ByConfig},
			})
		}
	}
	waive := func(g isolation.Guarantee, reason string) isolation.Profile {
		return isolation.Profile{Waive: map[isolation.Guarantee]string{g: reason}}
	}
	tests := []struct {
		name    string
		change  func(*isolation.Report)
		profile isolation.Profile
		want    []isolation.Guarantee
	}{
		{name: "no gateway guarantees are demanded"},
		{
			name: "an enforced gateway finding of a newer version", change: finding("gateway.future", isolation.Enforced),
			want: []isolation.Guarantee{"gateway.future"},
		},
		{name: "an enforced finding of a newer version elsewhere", change: finding("network.future", isolation.Enforced)},
		{
			name: "a gateway finding of a newer version with a network",
			change: func(r *isolation.Report) {
				r.NoNetwork = false
				finding("gateway.future", isolation.Enforced)(r)
				for _, g := range gatewayGuarantees {
					finding(g, isolation.Enforced)(r)
				}
			},
		},
		{
			name: "an enforced gateway finding", change: finding(isolation.GatewayReachable, isolation.Enforced),
			want: []isolation.Guarantee{isolation.GatewayReachable},
		},
		{
			name: "a missing gateway finding", change: finding(isolation.NoRouting, isolation.Missing),
			want: []isolation.Guarantee{isolation.NoRouting},
		},
		{
			name: "a waiver does not cover a contradiction", change: finding(isolation.ArrivalIdentity, isolation.Enforced),
			profile: waive(isolation.ArrivalIdentity, "no gateway"),
			want:    []isolation.Guarantee{isolation.ArrivalIdentity},
		},
		{name: "a waiver of a gateway guarantee", profile: waive(isolation.NoRouting, "no gateway")},
		{
			name: "a waiver still needs a reason", profile: waive(isolation.NoRouting, " "),
			want: []isolation.Guarantee{isolation.NoRouting},
		},
		{
			name:   "the others are demanded",
			change: func(r *isolation.Report) { r.Findings = r.Findings[1:] },
			want:   []isolation.Guarantee{isolation.NoDirectTCP4},
		},
		{
			name:    "and can be waived",
			change:  func(r *isolation.Report) { r.Findings = r.Findings[1:] },
			profile: waive(isolation.NoDirectTCP4, "a test"),
		},
		{
			name:   "with a network the gateway is demanded",
			change: func(r *isolation.Report) { r.NoNetwork = false },
			want:   gatewayGuarantees,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := offline()
			if tc.change != nil {
				tc.change(&r)
			}
			if got := refusedFor(t, r.Check(tc.profile)); !slices.Equal(got, tc.want) {
				t.Errorf("problems = %q, want %q", got, tc.want)
			}
		})
	}
}

// A stored report keeps the mode. Without the field, which is how a version
// before it decodes the JSON, the report is refused: the gateway findings are
// missing.
func TestNoNetworkReportJSON(t *testing.T) {
	t.Parallel()

	data, err := json.Marshal(offline())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"no_network":true`) {
		t.Errorf("JSON = %s", data)
	}
	var back isolation.Report
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if !back.NoNetwork || back.Check(isolation.Profile{}) != nil {
		t.Errorf("decoded report = %+v", back)
	}

	// An older Report has no such field, so the decoder leaves it out.
	back.NoNetwork = false
	if got := refusedFor(t, back.Check(isolation.Profile{})); !slices.Equal(got, gatewayGuarantees) {
		t.Errorf("problems = %q, want %q", got, gatewayGuarantees)
	}

	data, err = json.Marshal(isolation.Report{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "no_network") {
		t.Errorf("JSON of a report with a network = %s", data)
	}
}
