package approval

import "slices"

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
// step is met. A vote counts for one step only, and only for a step of the
// group it was given for.
func progress(op Operation, req Requirement, votes []Decision) (open int, counted []string) {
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
		}
		if len(here) < step.Count {
			return i + 1, here
		}
		people = append(people, here...)
	}
	return 0, nil
}

// covers reports whether an approval that meets have is sure to meet want.
func covers(have, want Requirement) bool {
	for i, w := range want.Steps {
		// Steps are compared in place: progress gives a vote to one step only.
		if i >= len(have.Steps) || have.Steps[i].Approvers != w.Approvers || have.Steps[i].Count < w.Count {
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

// invalidates reports whether moving from the requirement an approval was
// collected under to the current one ends it. Both strategies apply. It
// returns an error wrapping ErrInvalidRequirement when the current requirement
// lacks what the stored strategy compares, so that a forgotten field does not
// end an approval.
func invalidates(stored, current Requirement) (bool, error) {
	switch {
	case stored.Invalidation == InvalidateOnChange && current.PolicyDigest == "",
		stored.Invalidation == InvalidateOnAnyChange && current.Revision == "":
		return false, ErrInvalidRequirement
	}
	for _, s := range []Invalidation{stored.Invalidation, current.Invalidation} {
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
