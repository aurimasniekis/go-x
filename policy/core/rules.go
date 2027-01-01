package policy

// RuleRef names one rule of a compiled program. Rule is "" for the default of a
// policy.
type RuleRef struct {
	Layer  string `json:"layer"`
	Policy string `json:"policy"`
	Rule   string `json:"rule,omitempty"`
	// Disabled says that the rule, or its policy, is disabled and never runs.
	Disabled bool `json:"disabled,omitzero"`
}

// Rules lists every rule and default of the program: layer by layer, policy by
// policy, the rules of a policy in evaluation order and then its default. It
// returns a new slice on every call, and none for a nil program.
func (p *Program) Rules() []RuleRef {
	if p == nil {
		return nil
	}
	var out []RuleRef
	for _, l := range p.layers {
		for _, cp := range l.policies {
			for _, r := range cp.rules {
				out = append(out, RuleRef{Layer: l.name, Policy: cp.id, Rule: r.id, Disabled: cp.disabled || r.disabled})
			}
			if cp.fallback != nil {
				out = append(out, RuleRef{Layer: l.name, Policy: cp.id, Disabled: cp.disabled})
			}
		}
	}
	return out
}
