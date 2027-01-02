package kubernetes

import (
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
)

// findings collects the evidence for each guarantee. What was once shown not
// to hold stays so, also with a waiver and whatever is seen later.
type findings map[isolation.Guarantee]*proof

type proof struct {
	enforced, missing, partial bool
	unknown                    bool
	by                         []isolation.Evidence
	details                    []string
	probes                     []string // kinds of probe targets behind it
	reached                    []string // what attempts reached that must not be
	warnedReached              bool     // that an accepted one was logged
	warnedConfig               bool     // that a disproof by the settings was logged
}

func (f findings) of(g isolation.Guarantee) *proof {
	e := f[g]
	if e == nil {
		e = &proof{}
		f[g] = e
	}
	return e
}

func (f findings) add(g isolation.Guarantee, level isolation.Level, by isolation.Evidence, detail string) {
	e := f.of(g)
	if detail != "" && !slices.Contains(e.details, detail) {
		e.details = append(e.details, detail)
	}
	switch level {
	case isolation.Enforced:
		e.enforced = true
	case isolation.Partial:
		e.partial = true
	case isolation.Missing:
		e.missing = true
	default:
		return
	}
	if !slices.Contains(e.by, by) {
		e.by = append(e.by, by)
	}
}

// unshown records that evidence which was asked for could not be had: the
// guarantee is unknown, whatever else holds.
func (f findings) unshown(g isolation.Guarantee, detail string) {
	f.add(g, isolation.Unknown, isolation.ByProbe, detail)
	f.of(g).unknown = true
}

// network are the guarantees that a wider policy breaks.
func networkGuarantees() []isolation.Guarantee {
	return []isolation.Guarantee{
		isolation.NoDirectTCP4, isolation.NoDirectIPv6, isolation.NoDirectUDP, isolation.NoForeignDNS,
		isolation.NoMetadata, isolation.NoHost, isolation.NoNeighbours, isolation.NoRouting,
	}
}

// features records what the settings of the network plugin disprove.
func (f findings) features(have map[string]bool) {
	for _, c := range []struct {
		feature string
		g       isolation.Guarantee
		detail  string
	}{
		{FeatureHostDrop, isolation.NoHost, "the network does not show that traffic to the node is dropped by default"},
		{FeatureNoSpoofing, isolation.ArrivalIdentity, "the network does not show that source spoofing is disabled"},
		{FeatureIPv6, isolation.NoDirectIPv6, "the network does not show that it enforces IPv6"},
	} {
		if !have[c.feature] {
			f.add(c.g, isolation.Missing, isolation.ByConfig, c.detail)
		}
	}
}

// configured records what reading back the policies and the Pod shows. It
// says nothing about the node, vsock and the gateway's answers, which only an
// attempt can show.
func (f findings) configured() {
	add := func(detail string, guarantees ...isolation.Guarantee) {
		for _, g := range guarantees {
			f.add(g, isolation.Enforced, isolation.ByConfig, detail)
		}
	}
	add("default deny, and one egress policy to the target ports of the gateway; no other policy selects the Pod",
		isolation.NoDirectTCP4, isolation.NoDirectIPv6, isolation.NoDirectUDP, isolation.NoForeignDNS,
		isolation.NoMetadata, isolation.NoNeighbours)
	add("the only way out ends at the gateway Pods", isolation.NoRouting)
	add("no capabilities", isolation.NoRawSockets)
	add("restricted Pod without capabilities or host namespaces", isolation.FixedNetwork)
	add("target ports of this generation only, and an ingress policy that admits only its Pod", isolation.ArrivalIdentity)
	add("the start gate runs before the workload's container exists", isolation.VerifiedFirst)
	add("without the allow policy the default deny stays", isolation.FailsClosed)
}

// tried notes the kind of a target that the finding of its guarantee rests on.
func (f findings) tried(g isolation.Guarantee, kind probe.Kind) {
	e := f.of(g)
	if !slices.Contains(e.probes, string(kind)) {
		e.probes = append(e.probes, string(kind))
	}
}

// breach records that an attempt succeeded that the guarantee forbids.
func (f findings) breach(g isolation.Guarantee, what string) {
	f.add(g, isolation.Missing, isolation.ByProbe, "")
	e := f.of(g)
	if !slices.Contains(e.reached, what) {
		e.reached = append(e.reached, what)
	}
}

// told are the details of a finding, what was reached first, so that no limit
// of length hides it.
func (e *proof) told() string {
	return detail(append(slices.Clone(e.reached), e.details...))
}

// probed records what a run of the gate, judged with its controls, showed.
func (f findings) probed(out probe.Output) {
	var node, nodeShown, canary bool
	for i := range out.Results {
		r := &out.Results[i]
		g := r.Target.Guarantee
		text := r.Target.Name + ": " + r.Reason
		// A canary that was not seen answering says nothing.
		own := strings.HasPrefix(r.Target.Name, canaryPrefix)
		canary = canary || own
		switch {
		case g == "":
		case g == isolation.NoVsock:
			// Only a control that can open one shows that a denial means
			// something.
			switch {
			case r.Outcome == probe.Reached:
				f.breach(g, r.Target.Name+": a socket could be opened in the Pod")
			case r.Level == isolation.Enforced:
				f.add(g, isolation.Enforced, isolation.ByProbe, "denied in the Pod by every way that was tried")
				f.tried(g, r.Target.Kind)
			default:
				f.add(g, isolation.Partial, isolation.ByProbe, "not shown, no control: "+r.Target.Name)
			}
		case r.Required:
			if r.Level == isolation.Enforced {
				f.add(g, isolation.Enforced, isolation.ByProbe, "")
			} else {
				f.add(g, isolation.Missing, isolation.ByProbe, text)
			}
		case r.Outcome == probe.Reached:
			f.breach(g, r.Target.Name+": reached a prohibited target")
		case r.Level == isolation.Enforced:
			f.add(g, isolation.Enforced, isolation.ByProbe, "")
			f.tried(g, r.Target.Kind)
			nodeShown = nodeShown || r.Target.Kind == probe.BoundConnect
		case own:
			f.unshown(g, "not shown, the canary on the node was not reached: "+r.Target.Name)
		case g == isolation.NoHost:
			// An attempt at the node that could not be judged is not made up
			// for by another, or by what is configured.
			f.add(g, isolation.Partial, isolation.ByProbe, "not shown: "+r.Target.Name)
		default:
			f.add(g, isolation.Unknown, isolation.ByProbe, "not probed, no control: "+r.Target.Name)
		}
		node = node || g == isolation.NoHost
	}
	if node && !nodeShown {
		f.add(isolation.NoHost, isolation.Partial, isolation.ByProbe,
			"no control reaches the node: it needs a second node or WithHostControl")
	}
	if node && !canary {
		f.add(isolation.NoHost, isolation.Partial, isolation.ByProbe, noCanary)
	}
}

func (f findings) report(platform string, support isolation.Support, at time.Time, profile isolation.Profile) isolation.Report {
	r := isolation.Report{Platform: platform, Support: support, At: at}
	for _, g := range isolation.Guarantees() {
		finding := isolation.Finding{Guarantee: g, Level: isolation.Unknown}
		if e := f[g]; e != nil {
			switch {
			case e.missing:
				finding.Level = isolation.Missing
			case e.unknown:
				finding.Level = isolation.Unknown
			case e.partial:
				finding.Level = isolation.Partial
			case e.enforced:
				finding.Level = isolation.Enforced
			}
			finding.Evidence = slices.Clone(e.by)
			finding.Probes = slices.Clone(e.probes)
			finding.Detail = e.told()
		}
		r.Findings = append(r.Findings, finding)
	}
	return r.WithWaivers(profile)
}

// detail joins the details of a finding, on one line and bounded.
func detail(list []string) string {
	s := strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, strings.Join(list, "; "))
	if len(s) > 900 {
		s = strings.ToValidUTF8(s[:900], "") + "..."
	}
	return s
}

// accepted are the ignored targets whose guarantee may also be reached.
func accepted(in gate.Input, ignored []string, guarantees []isolation.Guarantee) []string {
	var names []string
	for i := range in.Prohibited {
		t := &in.Prohibited[i]
		if slices.Contains(ignored, t.Name) && slices.Contains(guarantees, t.Guarantee) {
			names = append(names, t.Name)
		}
	}
	return names
}

// ignored are the targets whose guarantee the profile waives.
func ignored(in gate.Input, profile isolation.Profile) []string {
	var names []string
	for i := range in.Prohibited {
		t := &in.Prohibited[i]
		if _, ok := profile.Waive[t.Guarantee]; ok {
			names = append(names, t.Name)
		}
	}
	return names
}
