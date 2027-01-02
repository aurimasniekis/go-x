package docker

import (
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// findings collects the evidence for each guarantee.
type findings map[isolation.Guarantee]*evidence

type evidence struct {
	enforced, missing, partial bool
	by                         []isolation.Evidence
	details                    []string
	// reached says what a probe reached although it must not be: the most
	// important of the details, which come first in the report.
	reached []string
	probes  []string // kinds of the targets that showed something
}

func (f findings) of(g isolation.Guarantee) *evidence {
	e := f[g]
	if e == nil {
		e = &evidence{}
		f[g] = e
	}
	return e
}

// add records what one source says about a guarantee.
func (f findings) add(g isolation.Guarantee, level isolation.Level, by isolation.Evidence, detail string) {
	e := f.of(g)
	switch level {
	case isolation.Enforced:
		e.enforced = true
	case isolation.Partial:
		e.partial = true
	case isolation.Missing:
		e.missing = true
	default:
		// Nothing was shown either way.
		e.details = append(e.details, string(by)+": "+detail)
		return
	}
	if !slices.Contains(e.by, by) {
		e.by = append(e.by, by)
	}
	e.details = append(e.details, detail)
}

// neededProbe says which guarantees no configuration shows: each rests on a
// probe of one kind, since the other kinds miss a way past it.
func neededProbe(g isolation.Guarantee) (probe.Kind, bool) {
	if g == isolation.NoHost {
		return probe.BoundUDP, true
	}
	if g == isolation.NoVsock {
		return probe.VsockAny, true
	}
	return "", false
}

// hostRemedy is what an operator can do about network.no_host.
const hostRemedy = "on the engine's host set net.ipv4.conf.all.rp_filter to 1 or 2, " +
	"then waive network.no_host: the platform does not read this setting"

// offlineHostRemedy is what can be done about network.no_host of a workload
// without an interface, where the setting of hostRemedy does not matter.
const offlineHostRemedy = "find out why no probe could try the host of the engine before waiving network.no_host"

// told is what a probe reached although it must not be, for a guarantee.
func (f findings) told(g isolation.Guarantee) string {
	if e := f[g]; e != nil {
		return strings.Join(e.reached, "; ")
	}
	return ""
}

// reachedRemedy is what can be done about an attempt that succeeded.
func reachedRemedy(g isolation.Guarantee, mode netMode) string {
	if !slices.Contains(acceptable(), g) {
		return "close the way: a waiver does not cover what was reached"
	}
	remedy := "close the way, or waive it and accept it with WithAcceptReached"
	if g == isolation.NoHost && mode == viaRelay {
		remedy = "on the engine's host set net.ipv4.conf.all.rp_filter to 1 or 2, " +
			"or waive it and accept it with WithAcceptReached"
	}
	return remedy
}

// reached returns a problem for every guarantee that an attempt reached and
// [WithAcceptReached] does not accept.
func (p *Platform) reached(f findings, profile isolation.Profile, mode netMode) violations {
	var problems violations
	for _, g := range isolation.Guarantees() {
		told := f.told(g)
		_, waived := profile.Waive[g]
		// Without a waiver the guarantee is refused whatever was accepted.
		if told == "" || (waived && slices.Contains(p.accepted, g)) {
			continue
		}
		problems = append(problems, isolation.Problem{
			Guarantee: g, Reason: clean("was reached (" + told + ")"), Remedy: reachedRemedy(g, mode),
		})
	}
	return problems
}

// addProbe notes that a target of a kind showed something about g.
func (f findings) addProbe(g isolation.Guarantee, kind probe.Kind) {
	e := f.of(g)
	if !slices.Contains(e.probes, string(kind)) {
		e.probes = append(e.probes, string(kind))
	}
}

func (f findings) config(g isolation.Guarantee, detail string) {
	f.add(g, isolation.Enforced, isolation.ByConfig, detail)
}

// worsen adds what from found missing or partial.
func (f findings) worsen(from findings) {
	for g, worse := range from {
		if !worse.missing && !worse.partial {
			continue
		}
		e := f.of(g)
		e.missing, e.partial = e.missing || worse.missing, e.partial || worse.partial
		for _, by := range worse.by {
			if !slices.Contains(e.by, by) {
				e.by = append(e.by, by)
			}
		}
		for _, kind := range worse.probes {
			f.addProbe(g, probe.Kind(kind))
		}
		for _, reached := range worse.reached {
			if !slices.Contains(e.reached, reached) {
				e.reached = append(e.reached, reached)
			}
		}
		for _, detail := range worse.details {
			if !slices.Contains(e.details, detail) {
				e.details = append(e.details, detail)
			}
		}
	}
}

// probed adds what a probe showed. A prohibited target that was reached is a
// violation also without a control.
func (f findings) probed(out probe.Output) {
	for i := range out.Results {
		r := &out.Results[i]
		g := r.Target.Guarantee
		if g == "" {
			continue
		}
		level, detail := r.Level, r.Target.Name+": "+r.Reason
		switch {
		case !r.Required && r.Outcome == probe.Reached:
			level = isolation.Missing
			f.of(g).reached = append(f.of(g).reached, detail)
		case level == isolation.Unknown && boundElsewhere(r.Target):
			// The configuration would show it enforced, although a socket
			// that needs no route was not tried.
			level = isolation.Partial
		}
		f.add(g, level, isolation.ByProbe, detail)
		if level == isolation.Enforced || level == isolation.Missing || level == isolation.Partial {
			f.addProbe(g, r.Target.Kind)
		}
	}
}

// boundElsewhere reports whether t is a bound probe to a neighbor or to the
// outside, both of which a control reaches. One to the engine's host or to a
// metadata address is expected to show nothing where nothing is wrong.
func boundElsewhere(t probe.Target) bool {
	return t.Kind == probe.BoundUDP &&
		(t.Guarantee == isolation.NoNeighbours || t.Guarantee == isolation.NoDirectUDP)
}

// report makes the report. A guarantee is missing if any source says so, else
// partial if any does, else enforced if any source gave evidence for it and,
// for those of neededProbe, a probe of that kind did.
func (f findings) report(platform string, support isolation.Support, at time.Time) isolation.Report {
	r := isolation.Report{Platform: platform, Support: support, At: at}
	for _, g := range isolation.Guarantees() {
		finding := isolation.Finding{Guarantee: g, Level: isolation.Unknown}
		if e := f[g]; e != nil {
			switch {
			case e.missing:
				finding.Level = isolation.Missing
			case e.partial:
				finding.Level = isolation.Partial
			case e.enforced:
				finding.Level = isolation.Enforced
			}
			details := slices.Clone(e.reached)
			for _, detail := range e.details {
				if !slices.Contains(e.reached, detail) {
					details = append(details, detail)
				}
			}
			if kind, needed := neededProbe(g); needed && finding.Level == isolation.Enforced &&
				!slices.Contains(e.probes, string(kind)) {
				finding.Level = isolation.Unknown
				details = append(details, "no "+string(kind)+" probe with a control showed it")
			}
			finding.Evidence = slices.Clone(e.by)
			finding.Probes = slices.Clone(e.probes)
			finding.Detail = clean(strings.Join(details, "; "))
			if g == isolation.NoHost && finding.Level != isolation.Enforced {
				finding.Remedy = hostRemedy
			}
		}
		r.Findings = append(r.Findings, finding)
	}
	return r
}
