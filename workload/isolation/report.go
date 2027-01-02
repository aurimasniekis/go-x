package isolation

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Level says how well a guarantee holds.
type Level string

// The levels. Only Enforced satisfies [Report.Check].
const (
	Enforced Level = "enforced"
	Partial  Level = "partial"
	Missing  Level = "missing"
	Unknown  Level = "unknown" // not checked, or the check could not run
)

// Evidence says what a [Level] rests on.
type Evidence string

// The kinds of evidence. A version alone never makes a guarantee count.
const (
	ByVersion Evidence = "version"
	ByConfig  Evidence = "configuration" // read back from the platform after creation
	ByProbe   Evidence = "probe"         // tried, with a positive control
)

// Support is the state of a platform variant in the compatibility matrix of
// its module.
type Support string

// The states of a platform variant.
const (
	Verified     Support = "verified"
	Unverified   Support = "implemented_unverified"
	Experimental Support = "experimental"
	Unsupported  Support = "unsupported"
	Incompatible Support = "incompatible" // cannot give the requested guarantees
)

// Finding is one line of a [Report].
type Finding struct {
	Guarantee Guarantee  `json:"guarantee"`
	Level     Level      `json:"level"`
	Evidence  []Evidence `json:"evidence"`
	Detail    string     `json:"detail,omitempty"`
	Remedy    string     `json:"remedy,omitempty"` // what an operator can do about it
	// Probes names the kinds of probe targets behind the finding, as package
	// probe spells them, such as "bound_udp". A platform that has Enforced for
	// NoHost or NoVsock names them here, as isolationtest requires; Check does
	// not read it.
	Probes []string `json:"probes,omitempty"`
}

// Waiver is a guarantee that a caller has decided to do without, and why.
type Waiver struct {
	Guarantee Guarantee `json:"guarantee"`
	Reason    string    `json:"reason"`
}

// Report is the result of a check. Decode JSON into a new value: decoding into
// one that was used keeps the fields that the JSON leaves out.
type Report struct {
	Platform string    `json:"platform"` // such as "docker 29.7.2 rootless"
	Support  Support   `json:"support"`
	Findings []Finding `json:"findings"`
	// Waivers are the waivers of the profile the report was made for, so that
	// whoever reads the report sees them. Platforms set it with
	// [Report.WithWaivers]. [Report.Check] does not read it: only the Profile
	// it is given waives anything.
	Waivers []Waiver  `json:"waivers,omitempty"`
	At      time.Time `json:"at"`
	// NoNetwork says that the workload reaches nothing over a network, not
	// even the gateway. Set it from what was built and read back, never from
	// what was asked for.
	NoNetwork bool `json:"no_network,omitempty"`
}

// Profile is what a caller demands. The zero Profile demands every guarantee.
// A waiver does not expire. Decode JSON into a new value: decoding into one
// that was used adds to its waivers.
type Profile struct {
	// Waive lists guarantees the caller does without, each with its reason,
	// which needs a letter or a digit. A waiver without one, or of a name that
	// is no guarantee, is a problem of its own.
	Waive map[Guarantee]string `json:"waive,omitempty"`
	// AllowStates lists the support states of a platform that are acceptable.
	// Empty means Verified and Unverified. A report without a state is refused
	// whatever is listed.
	AllowStates []Support `json:"allow_states,omitempty"`
}

// WithWaivers returns a copy of the report that lists the waivers of p,
// ordered by guarantee name.
func (r Report) WithWaivers(p Profile) Report {
	r.Waivers = nil
	for _, g := range slices.Sorted(maps.Keys(p.Waive)) {
		r.Waivers = append(r.Waivers, Waiver{Guarantee: g, Reason: p.Waive[g]})
	}
	return r
}

// Check returns nil only if the support state of the report is allowed by p,
// every waiver of p is valid, and each guarantee of [Guarantees] that p does
// not waive (and that a report with NoNetwork can have, see below) is
// Enforced by configuration or probe. A guarantee with more than one finding must satisfy that in every one of them, and a guarantee with no
// finding is refused. A finding for a guarantee that this version does not
// know, as a newer platform may report, must satisfy the same.
//
// With r.NoNetwork there is no gateway: Check does not demand
// [GatewayReachable], [ArrivalIdentity] and [NoRouting], and refuses a report
// that has a finding for one of them, or for any other name that begins with
// "gateway.", since it contradicts itself; a waiver does not change that. The other guarantees are demanded as always, and a
// waiver still needs its reason. A caller that asked for a network or for none
// compares r.NoNetwork with what it asked for: Check cannot.
//
// Check does not look at Report.At: how old a report may be is the caller's
// decision.
//
// The error is a [*RefusedError] that lists every problem, one for each
// guarantee that fails (from its first finding that does): first the support
// state, then the guarantees in the order of [Guarantees], then findings for
// unknown names by name, then waivers of unknown names. It matches [ErrRefused].
func (r Report) Check(p Profile) error {
	var problems []Problem

	allowed := p.AllowStates
	if len(allowed) == 0 {
		allowed = []Support{Verified, Unverified}
	}
	if r.Support == "" || !slices.Contains(allowed, r.Support) {
		problems = append(problems, Problem{
			Reason: fmt.Sprintf("platform support is %q, which the profile does not allow", r.Support),
			Remedy: "use a verified platform, or list this state in Profile.AllowStates",
		})
	}

	for _, g := range guarantees() {
		reason, waived := p.Waive[g]
		if waived && strings.IndexFunc(reason, isWord) < 0 {
			problems = append(problems, Problem{
				Guarantee: g,
				Reason:    "waived without a reason",
				Remedy:    "give the reason in Profile.Waive, or remove the waiver",
			})
			continue
		}
		if r.NoNetwork && ofGateway(g) {
			if slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.Guarantee == g }) {
				problems = append(problems, contradiction(g))
			}
			continue
		}
		if waived {
			continue
		}
		if problem, ok := r.problem(g); ok {
			problems = append(problems, problem)
		}
	}

	var others []Guarantee
	for _, f := range r.Findings {
		if !known(f.Guarantee) {
			others = append(others, f.Guarantee)
		}
	}
	slices.Sort(others)
	for _, g := range slices.Compact(others) {
		if r.NoNetwork && strings.HasPrefix(string(g), "gateway.") {
			problems = append(problems, contradiction(g))
			continue
		}
		if problem, ok := r.problem(g); ok {
			problems = append(problems, problem)
		}
	}

	for _, g := range slices.Sorted(maps.Keys(p.Waive)) {
		if !known(g) {
			problems = append(problems, Problem{
				Guarantee: g,
				Reason:    "waived, but there is no such guarantee",
				Remedy:    "use a name from Guarantees, or remove the waiver",
			})
		}
	}

	if problems == nil {
		return nil
	}
	return &RefusedError{Platform: r.Platform, Problems: problems}
}

// ofGateway reports whether g says something about the gateway, which a
// workload without a network does not have.
func ofGateway(g Guarantee) bool {
	return g == GatewayReachable || g == ArrivalIdentity || g == NoRouting
}

// contradiction is the problem of a gateway finding in a report without a
// network.
func contradiction(g Guarantee) Problem {
	return Problem{
		Guarantee: g,
		Reason:    "is in the report of a workload without a network",
		Remedy:    "report no gateway guarantee without a network",
	}
}

// isWord reports whether r is part of a word. A reason needs at least one such
// rune: spaces and invisible characters say nothing.
func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// problem returns what is wrong with the findings for g, if anything.
func (r Report) problem(g Guarantee) (Problem, bool) {
	found := false
	for _, f := range r.Findings {
		if f.Guarantee != g {
			continue
		}
		found = true

		var reason string
		switch {
		case f.Level == Partial:
			reason = "holds only partially"
		case f.Level == Missing:
			reason = "does not hold"
		case f.Level == Unknown:
			reason = "is unknown"
		case f.Level != Enforced:
			reason = fmt.Sprintf("has the unknown level %q", f.Level)
		case slices.Contains(f.Evidence, ByConfig) || slices.Contains(f.Evidence, ByProbe):
			continue
		case slices.Contains(f.Evidence, ByVersion):
			reason = "rests on a version number alone"
		default:
			reason = "has no evidence"
		}
		if f.Detail != "" {
			reason += ": " + f.Detail
		}
		fix := f.Remedy
		if fix == "" {
			fix = remedy(g)
		}
		return Problem{Guarantee: g, Reason: reason, Remedy: fix}, true
	}
	if found {
		return Problem{}, false
	}
	return Problem{Guarantee: g, Reason: "is not in the report", Remedy: remedy(g)}, true
}
