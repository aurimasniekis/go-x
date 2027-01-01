package approval

import (
	"slices"
	"time"
)

// excluded reports why actor may not approve op under req, or nil.
func excluded(actor string, op Operation, req Requirement) error {
	if !req.AllowSelfApproval && (actor == op.Requester || actor == op.Executor) {
		return ErrSelfApproval
	}
	if (req.ExcludeOriginator && actor == op.Originator) || (req.ExcludeOwner && actor == op.Owner) {
		return ErrExcluded
	}
	return nil
}

// progress counts the approvals in votes towards req. It returns the first
// step that is not met, from 1, and who already counts for it, or 0 when every
// step is met, and then the time of the latest vote that counts. A vote counts for one step only, and only for a step of the
// group it was given for.
func progress(op Operation, req Requirement, votes []Decision) (open int, counted []string, last time.Time) {
	taken := make([]bool, len(votes))
	var people []string
	for i, step := range req.Steps {
		var here []string
		for j, v := range votes {
			if len(here) == step.Count {
				break
			}
			if taken[j] || !v.Approve || v.Approvers != step.Approvers || excluded(v.Actor, op, req) != nil ||
				slices.Contains(here, v.Actor) || (req.DistinctApprovers && slices.Contains(people, v.Actor)) {
				continue
			}
			taken[j] = true
			here = append(here, v.Actor)
			if v.At.After(last) {
				last = v.At
			}
		}
		if len(here) < step.Count {
			return i + 1, here, time.Time{}
		}
		people = append(people, here...)
	}
	return 0, nil, last
}

// covers reports whether an approval that meets have is sure to meet want.
func covers(have, want Requirement) bool {
	for i, w := range want.Steps {
		// Steps are compared in place: progress gives a vote to one step only.
		if i >= len(have.Steps) || have.Steps[i].Approvers != w.Approvers || have.Steps[i].Count < w.Count {
			return false
		}
	}
	for _, s := range want.strategies() {
		if s != Revalidate && !slices.Contains(have.strategies(), s) {
			return false
		}
	}
	return (want.AllowSelfApproval || !have.AllowSelfApproval) &&
		(!want.ExcludeOriginator || have.ExcludeOriginator) &&
		(!want.ExcludeOwner || have.ExcludeOwner) &&
		(!want.DistinctApprovers || have.DistinctApprovers) &&
		have.MinGroups >= want.MinGroups && have.Uses <= want.Uses && have.ValidFor <= want.ValidFor
}

// material reports whether two requirements differ in what an approver agreed
// to: who must approve, how long and how often, or what is permitted.
func material(a, b Requirement) bool {
	return !slices.Equal(a.Steps, b.Steps) || a.ValidFor != b.ValidFor || a.Uses != b.Uses ||
		a.AllowSelfApproval != b.AllowSelfApproval || a.ExcludeOriginator != b.ExcludeOriginator ||
		a.ExcludeOwner != b.ExcludeOwner || a.DistinctApprovers != b.DistinctApprovers ||
		a.MinGroups != b.MinGroups || a.Permission != b.Permission
}

// strategies returns every strategy of r.
func (r Requirement) strategies() []Invalidation {
	return append([]Invalidation{r.Invalidation}, r.AlsoInvalidate...)
}

// withStrategies returns r with the strategies in all, each once, the strictest
// in Invalidation.
func (r Requirement) withStrategies(all []Invalidation) Requirement {
	r.Invalidation, r.AlsoInvalidate = Revalidate, nil
	for _, s := range []Invalidation{InvalidateOnAnyChange, InvalidateOnChange, InvalidateOnMaterialChange} {
		switch {
		case !slices.Contains(all, s):
		case r.Invalidation == Revalidate:
			r.Invalidation = s
		default:
			r.AlsoInvalidate = append(r.AlsoInvalidate, s)
		}
	}
	return r
}

// invalidates reports whether moving from the requirement an approval was
// collected under to the current one ends it. The strategies of both apply. It
// returns an error wrapping ErrInvalidRequirement when the current requirement
// lacks what a stored strategy compares, so that a forgotten field does not
// end an approval.
func invalidates(stored, current Requirement) (bool, error) {
	kept := stored.strategies()
	if slices.Contains(kept, InvalidateOnChange) && current.PolicyDigest == "" ||
		slices.Contains(kept, InvalidateOnAnyChange) && current.Revision == "" {
		return false, ErrInvalidRequirement
	}
	for _, s := range append(kept, current.strategies()...) {
		switch s {
		case InvalidateOnChange:
			if stored.PolicyDigest != current.PolicyDigest {
				return true, nil
			}
		case InvalidateOnAnyChange:
			if stored.Revision != current.Revision {
				return true, nil
			}
		case InvalidateOnMaterialChange:
			if material(stored, current) {
				return true, nil
			}
		case Revalidate:
		}
	}
	return false, nil
}
