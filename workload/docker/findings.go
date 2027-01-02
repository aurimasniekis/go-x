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
		level := r.Level
		if !r.Required && r.Outcome == probe.Reached {
			level = isolation.Missing
		}
		f.add(g, level, isolation.ByProbe, r.Target.Name+": "+r.Reason)
	}
}

// report makes the report. A guarantee is missing if any source says so, else
// partial if any does, else enforced if any source gave evidence for it.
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
			finding.Evidence = slices.Clone(e.by)
			finding.Detail = clean(strings.Join(e.details, "; "))
		}
		r.Findings = append(r.Findings, finding)
	}
	return r
}
