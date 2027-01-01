package isolation_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// full is a report that passes the zero profile.
func full() isolation.Report {
	r := isolation.Report{Platform: "test 1", Support: isolation.Verified}
	for _, g := range isolation.Guarantees() {
		r.Findings = append(r.Findings, isolation.Finding{
			Guarantee: g, Level: isolation.Enforced, Evidence: []isolation.Evidence{isolation.ByProbe},
		})
	}
	return r
}

// with returns full with the finding of g replaced by the given ones.
func with(g isolation.Guarantee, findings ...isolation.Finding) isolation.Report {
	r := full()
	r.Findings = slices.DeleteFunc(r.Findings, func(f isolation.Finding) bool { return f.Guarantee == g })
	for _, f := range findings {
		f.Guarantee = g
		r.Findings = append(r.Findings, f)
	}
	return r
}

func problems(t *testing.T, err error) []isolation.Problem {
	t.Helper()
	if err == nil {
		return nil
	}
	refused, ok := errors.AsType[*isolation.RefusedError](err)
	if !ok || !errors.Is(err, isolation.ErrRefused) {
		t.Fatalf("error %v is not a refusal", err)
	}
	for _, p := range refused.Problems {
		if p.Reason == "" || p.Remedy == "" {
			t.Errorf("problem without a reason or a remedy: %+v", p)
		}
	}
	return refused.Problems
}

func TestGuaranteeNames(t *testing.T) {
	t.Parallel()

	// Callers store these names: a change here breaks them.
	want := []isolation.Guarantee{
		"network.no_direct_ipv4", "network.no_direct_ipv6", "network.no_direct_udp",
		"network.no_foreign_dns", "network.no_metadata", "network.no_host",
		"network.no_neighbours", "network.no_raw_sockets", "host.no_vsock", //nolint:misspell // the stored name
		"gateway.no_routing", "network.cannot_change", "gateway.reachable",
		"gateway.arrival_identity", "start.verified_before_start", "failure.closed",
	}
	if got := isolation.Guarantees(); !slices.Equal(got, want) {
		t.Errorf("Guarantees() = %v, want %v", got, want)
	}
}

func TestCheckLevelsAndEvidence(t *testing.T) {
	t.Parallel()

	levels := []isolation.Level{isolation.Enforced, isolation.Partial, isolation.Missing, isolation.Unknown, "", "ENFORCED"}
	evidence := []struct {
		name   string
		list   []isolation.Evidence
		counts bool
	}{
		{name: "none"},
		{name: "version", list: []isolation.Evidence{isolation.ByVersion}},
		{name: "unheard of", list: []isolation.Evidence{"promise"}},
		{name: "configuration", list: []isolation.Evidence{isolation.ByConfig}, counts: true},
		{name: "probe", list: []isolation.Evidence{isolation.ByProbe}, counts: true},
		{name: "version and probe", list: []isolation.Evidence{isolation.ByVersion, isolation.ByProbe}, counts: true},
	}
	for _, level := range levels {
		for _, ev := range evidence {
			t.Run(string(level)+"/"+ev.name, func(t *testing.T) {
				t.Parallel()
				for _, g := range isolation.Guarantees() {
					err := with(g, isolation.Finding{Level: level, Evidence: ev.list}).Check(isolation.Profile{})
					got := problems(t, err)
					if level == isolation.Enforced && ev.counts {
						if err != nil {
							t.Fatalf("%s: Check = %v, want nil", g, err)
						}
						continue
					}
					if len(got) != 1 || got[0].Guarantee != g {
						t.Fatalf("%s: problems = %+v, want one for it", g, got)
					}
				}
			})
		}
	}
}

func TestCheckAbsentAndRepeated(t *testing.T) {
	t.Parallel()

	good := isolation.Finding{Level: isolation.Enforced, Evidence: []isolation.Evidence{isolation.ByConfig}}
	tests := []struct {
		name     string
		findings []isolation.Finding
		reason   string
	}{
		{name: "absent", reason: "is not in the report"},
		{name: "enforced twice", findings: []isolation.Finding{good, good}},
		{
			name:     "a good finding does not hide a bad one",
			findings: []isolation.Finding{good, {Level: isolation.Missing, Detail: "a route"}},
			reason:   "does not hold: a route",
		},
		{
			name:     "version alone",
			findings: []isolation.Finding{{Level: isolation.Enforced, Evidence: []isolation.Evidence{isolation.ByVersion}}},
			reason:   "rests on a version number alone",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := problems(t, with(isolation.NoHost, tc.findings...).Check(isolation.Profile{}))
			switch {
			case tc.reason == "" && len(got) != 0:
				t.Errorf("problems = %+v, want none", got)
			case tc.reason != "" && (len(got) != 1 || got[0].Reason != tc.reason):
				t.Errorf("problems = %+v, want the reason %q", got, tc.reason)
			}
		})
	}

	t.Run("the zero report", func(t *testing.T) {
		t.Parallel()
		got := problems(t, isolation.Report{}.Check(isolation.Profile{}))
		if want := len(isolation.Guarantees()) + 1; len(got) != want {
			t.Errorf("%d problems, want %d", len(got), want)
		}
	})
}

// A newer platform may report a guarantee that this version does not know: it
// passes only when it is enforced with evidence that counts.
func TestCheckUnknownGuarantee(t *testing.T) {
	t.Parallel()

	const added isolation.Guarantee = "network.added_later"
	tests := []struct {
		name     string
		findings []isolation.Finding
		reason   string
	}{
		{name: "enforced", findings: []isolation.Finding{{Level: isolation.Enforced, Evidence: []isolation.Evidence{isolation.ByProbe}}}},
		{name: "missing", findings: []isolation.Finding{{Level: isolation.Missing}}, reason: "does not hold"},
		{name: "unknown", findings: []isolation.Finding{{Level: isolation.Unknown}}, reason: "is unknown"},
		{
			name:     "version alone",
			findings: []isolation.Finding{{Level: isolation.Enforced, Evidence: []isolation.Evidence{isolation.ByVersion}}},
			reason:   "rests on a version number alone",
		},
		{
			name: "one bad of two",
			findings: []isolation.Finding{
				{Level: isolation.Enforced, Evidence: []isolation.Evidence{isolation.ByProbe}},
				{Level: isolation.Partial},
			},
			reason: "holds only partially",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := problems(t, with(added, tc.findings...).Check(isolation.Profile{}))
			switch {
			case tc.reason == "" && len(got) != 0:
				t.Errorf("problems = %+v, want none", got)
			case tc.reason != "" && (len(got) != 1 || got[0].Guarantee != added || got[0].Reason != tc.reason):
				t.Errorf("problems = %+v, want %q", got, tc.reason)
			}
		})
	}
}

func TestCheckSupport(t *testing.T) {
	t.Parallel()

	tests := []struct {
		support isolation.Support
		allow   []isolation.Support
		refused bool
	}{
		{support: isolation.Verified},
		{support: isolation.Unverified},
		{support: isolation.Experimental, refused: true},
		{support: isolation.Unsupported, refused: true},
		{support: isolation.Incompatible, refused: true},
		{support: "", refused: true},
		{support: isolation.Experimental, allow: []isolation.Support{isolation.Experimental}},
		{support: isolation.Verified, allow: []isolation.Support{isolation.Experimental}, refused: true},
		{support: isolation.Verified, allow: []isolation.Support{}},
		{support: "", allow: []isolation.Support{""}, refused: true},
	}
	for _, tc := range tests {
		r := full()
		r.Support = tc.support
		got := problems(t, r.Check(isolation.Profile{AllowStates: tc.allow}))
		if (len(got) == 1) != tc.refused || len(got) > 1 {
			t.Errorf("support %q allow %v: problems = %+v", tc.support, tc.allow, got)
		}
	}
}

func TestWaivers(t *testing.T) {
	t.Parallel()

	r := with(isolation.NoVsock, isolation.Finding{Level: isolation.Missing})
	waive := func(reason string) isolation.Profile {
		return isolation.Profile{Waive: map[isolation.Guarantee]string{isolation.NoVsock: reason}}
	}

	if err := r.Check(waive("no hypervisor here")); err != nil {
		t.Errorf("Check with a waiver = %v", err)
	}
	for _, reason := range []string{"", " \t", string(rune(0x200b)), "-"} {
		got := problems(t, r.Check(waive(reason)))
		if len(got) != 1 || got[0].Guarantee != isolation.NoVsock || got[0].Reason != "waived without a reason" {
			t.Errorf("reason %q: problems = %+v", reason, got)
		}
		// A reason is needed even when the guarantee holds.
		if err := full().Check(waive(reason)); err == nil {
			t.Errorf("reason %q passed on a full report", reason)
		}
	}
	got := problems(t, full().Check(isolation.Profile{Waive: map[isolation.Guarantee]string{"network.no_vsock": "typo"}}))
	if len(got) != 1 || got[0].Guarantee != "network.no_vsock" {
		t.Errorf("unknown name: problems = %+v", got)
	}

	// A waiver in the report waives nothing.
	seen := r.WithWaivers(waive("shown"))
	want := []isolation.Waiver{{Guarantee: isolation.NoVsock, Reason: "shown"}}
	if !slices.Equal(seen.Waivers, want) {
		t.Errorf("Waivers = %v, want %v", seen.Waivers, want)
	}
	if err := seen.Check(isolation.Profile{}); err == nil {
		t.Error("the waiver of the report was honored")
	}
	data, err := json.Marshal(seen)
	if err != nil || !strings.Contains(string(data), `"waivers":[{"guarantee":"host.no_vsock","reason":"shown"}]`) {
		t.Errorf("JSON = %s, %v", data, err)
	}
	if again := seen.WithWaivers(isolation.Profile{}); again.Waivers != nil {
		t.Errorf("Waivers = %v, want none", again.Waivers)
	}
}

func TestRefusedErrorJSON(t *testing.T) {
	t.Parallel()

	r := with(isolation.NoHost, isolation.Finding{Level: isolation.Partial, Detail: "one port", Remedy: "close it"})
	r.Support = isolation.Experimental
	r.Findings = slices.DeleteFunc(r.Findings, func(f isolation.Finding) bool {
		return f.Guarantee == isolation.NoDirectTCP4
	})
	p := isolation.Profile{Waive: map[isolation.Guarantee]string{"z.unknown": "r", "a.unknown": "r", isolation.NoVsock: ""}}

	err := r.Check(p)
	data, jerr := json.Marshal(err)
	if jerr != nil {
		t.Fatal(jerr)
	}
	const want = `{"platform":"test 1","problems":[` +
		`{"reason":"platform support is \"experimental\", which the profile does not allow","remedy":"use a verified platform, or list this state in Profile.AllowStates"},` +
		`{"guarantee":"network.no_direct_ipv4","reason":"is not in the report","remedy":"attach the workload only to a network with no route but the one to the gateway"},` +
		`{"guarantee":"network.no_host","reason":"holds only partially: one port","remedy":"close it"},` +
		`{"guarantee":"host.no_vsock","reason":"waived without a reason","remedy":"give the reason in Profile.Waive, or remove the waiver"},` +
		`{"guarantee":"a.unknown","reason":"waived, but there is no such guarantee","remedy":"use a name from Guarantees, or remove the waiver"},` +
		`{"guarantee":"z.unknown","reason":"waived, but there is no such guarantee","remedy":"use a name from Guarantees, or remove the waiver"}]}`
	if string(data) != want {
		t.Errorf("JSON =\n%s\nwant\n%s", data, want)
	}
	for _, part := range []string{"isolation: refused on test 1: platform ", "; network.no_host holds only partially: one port (close it)"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("Error() = %q, want %q in it", err, part)
		}
	}
}

func TestRefusedErrorText(t *testing.T) {
	t.Parallel()

	breaks := "a\nb\rc\td" + string(rune(0x2028)) + "e" + string(rune(0x2029)) + "f"
	err := &isolation.RefusedError{Platform: breaks, Problems: []isolation.Problem{{Reason: breaks, Remedy: breaks}}}
	const line = "a b c d e f"
	if want := "isolation: refused on " + line + ": platform " + line + " (" + line + ")"; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}

	for _, v := range []any{isolation.RefusedError{}, &isolation.RefusedError{}} {
		data, jerr := json.Marshal(v)
		if jerr != nil || string(data) != `{"platform":"","problems":[]}` {
			t.Errorf("JSON = %s, %v", data, jerr)
		}
	}
}

// A report without evidence must not pick up that of an earlier one.
func TestReportDecodeReused(t *testing.T) {
	t.Parallel()

	data, err := json.Marshal(isolation.Report{Findings: []isolation.Finding{{Guarantee: isolation.NoHost}}})
	if err != nil || !strings.Contains(string(data), `"evidence":null`) {
		t.Errorf("JSON = %s, %v", data, err)
	}
}

func BenchmarkReportCheck(b *testing.B) {
	r := full()
	for b.Loop() {
		if err := r.Check(isolation.Profile{}); err != nil {
			b.Fatal(err)
		}
	}
}
