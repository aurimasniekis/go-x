package egress

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	approval "github.com/aurimasniekis/go-x/approval/core"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// errObligation is an obligation this package cannot carry out.
var errObligation = errors.New("obligation cannot be carried out")

// errTLSDemands is two different demands on TLS that only meet here: one of the
// rules and one of the emergency document.
var errTLSDemands = fmt.Errorf("%w: two different %s demands", errObligation, ObligationTLS)

type demand uint8

const (
	demandNone demand = iota
	demandInspect
	demandPassthrough
)

// terms is what the obligations of one or more decisions ask for together.
type terms struct {
	demand     demand
	credential string
	approvals  []approvalTerm
	maxBody    *int64
	audit      bool
	webSocket  bool

	requestHeaders, responseHeaders headerTerms
	maxResponse                     *int64
}

// inspects reports terms that only an inspected request or response can carry
// out, beside a credential, an approval and a body limit.
func (t *terms) inspects() bool {
	return !t.requestHeaders.empty() || !t.responseHeaders.empty() || t.maxResponse != nil
}

// approvalTerm is one approval.require obligation.
type approvalTerm struct {
	step                                                 approval.Step
	uses, minGroups                                      int
	validFor, decideIn                                   time.Duration
	excludeOriginator, excludeOwner, distinct, allowSelf bool
	invalidation                                         approval.Invalidation
}

// add takes one obligation in. An error means there is no decision.
func (t *terms) add(o policy.Obligation) error {
	switch o.Type {
	case ObligationCredential:
		ref, ok := o.Parameters["reference"].(string)
		if !ok || ref == "" {
			return fmt.Errorf("%w: %s needs a reference", errObligation, o.Type)
		}
		if t.credential != "" && t.credential != ref {
			return fmt.Errorf("%w: two different %s obligations", errObligation, o.Type)
		}
		t.credential = ref
	case ObligationTLS:
		var d demand
		switch o.Parameters["mode"] {
		case TLSInspect:
			d = demandInspect
		case TLSPassthrough:
			d = demandPassthrough
		default:
			return fmt.Errorf("%w: %s needs the mode %q or %q", errObligation, o.Type, TLSInspect, TLSPassthrough)
		}
		if t.demand != demandNone && t.demand != d {
			return errTLSDemands
		}
		t.demand = d
	case ObligationBodyLimit:
		n, ok := integer(o.Parameters["max"])
		if !ok || n < 0 {
			return fmt.Errorf("%w: %s needs a max of 0 or more", errObligation, o.Type)
		}
		if t.maxBody == nil || n < *t.maxBody {
			t.maxBody = &n
		}
	case ObligationResponseLimit:
		n, ok := integer(o.Parameters["max"])
		if !ok || n < 0 || len(o.Parameters) != 1 {
			return fmt.Errorf("%w: %s needs a max of 0 or more", errObligation, o.Type)
		}
		if t.maxResponse == nil || n < *t.maxResponse {
			t.maxResponse = &n
		}
	case ObligationRequestHeaders:
		if err := t.requestHeaders.add(o.Parameters); err != nil {
			return fmt.Errorf("%s: %w", o.Type, err)
		}
	case ObligationResponseHeaders:
		if err := t.responseHeaders.add(o.Parameters); err != nil {
			return fmt.Errorf("%s: %w", o.Type, err)
		}
	case ObligationAudit:
		t.audit = true
	case ObligationWebSocket:
		t.webSocket = true
	case ObligationApproval:
		a, err := parseApproval(o.Parameters)
		if err != nil {
			return fmt.Errorf("%s: %w", o.Type, err)
		}
		t.approvals = append(t.approvals, a)
	default:
		return fmt.Errorf("%w: unknown obligation %q", errObligation, o.Type)
	}
	return nil
}

func integer(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		if n == math.Trunc(n) && math.Abs(n) < 1<<53 {
			return int64(n), true
		}
	}
	return 0, false
}

func parseApproval(p map[string]any) (approvalTerm, error) {
	a := approvalTerm{
		step: approval.Step{Count: 1}, uses: 1,
		validFor: approval.DefaultValidFor, decideIn: approval.DefaultDecideIn,
		invalidation: approval.Revalidate,
	}
	for key, value := range p {
		var ok bool
		switch key {
		case "approvers":
			a.step.Approvers, ok = value.(string)
		case "count":
			ok = positive(value, approval.MaxCount, &a.step.Count)
		case "uses":
			ok = positive(value, approval.MaxUses, &a.uses)
		case "min_groups":
			ok = positive(value, approval.MaxSteps, &a.minGroups)
		case "valid_for":
			ok = duration(value, &a.validFor)
		case "decide_in":
			ok = duration(value, &a.decideIn)
		case "exclude_originator":
			a.excludeOriginator, ok = value.(bool)
		case "exclude_owner":
			a.excludeOwner, ok = value.(bool)
		case "distinct_approvers":
			a.distinct, ok = value.(bool)
		case "allow_self_approval":
			a.allowSelf, ok = value.(bool)
		case "invalidation":
			s, _ := value.(string)
			a.invalidation = approval.Invalidation(s)
			ok = slices.Contains([]approval.Invalidation{
				approval.Revalidate, approval.InvalidateOnChange,
				approval.InvalidateOnAnyChange, approval.InvalidateOnMaterialChange,
			}, a.invalidation)
		default:
		}
		if !ok {
			return a, fmt.Errorf("%w: bad parameter %q", errObligation, key)
		}
	}
	if a.step.Approvers == "" {
		return a, fmt.Errorf("%w: approvers is required", errObligation)
	}
	return a, nil
}

func positive(v any, limit int, into *int) bool {
	n, ok := integer(v)
	if !ok || n < 1 || n > int64(limit) {
		return false
	}
	*into = int(n)
	return true
}

func duration(v any, into *time.Duration) bool {
	s, _ := v.(string)
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Millisecond {
		return false
	}
	*into = d
	return true
}

// requirement merges the approval obligations, taking the stricter of any two.
func requirement(terms []approvalTerm) approval.Requirement {
	first := terms[0]
	req := approval.Requirement{ValidFor: first.validFor, DecideIn: first.decideIn, Uses: first.uses, AllowSelfApproval: true}
	var strategies []approval.Invalidation
	for _, t := range terms {
		i := slices.IndexFunc(req.Steps, func(s approval.Step) bool { return s.Approvers == t.step.Approvers })
		if i < 0 {
			req.Steps = append(req.Steps, t.step)
		} else {
			req.Steps[i].Count = max(req.Steps[i].Count, t.step.Count)
		}
		req.ValidFor = min(req.ValidFor, t.validFor)
		req.DecideIn = min(req.DecideIn, t.decideIn)
		req.Uses = min(req.Uses, t.uses)
		req.MinGroups = max(req.MinGroups, t.minGroups)
		req.AllowSelfApproval = req.AllowSelfApproval && t.allowSelf
		req.ExcludeOriginator = req.ExcludeOriginator || t.excludeOriginator
		req.ExcludeOwner = req.ExcludeOwner || t.excludeOwner
		req.DistinctApprovers = req.DistinctApprovers || t.distinct
		if t.invalidation != approval.Revalidate && !slices.Contains(strategies, t.invalidation) {
			strategies = append(strategies, t.invalidation)
		}
	}
	if len(strategies) > 0 {
		req.Invalidation, req.AlsoInvalidate = strategies[0], strategies[1:]
	}
	return req
}
