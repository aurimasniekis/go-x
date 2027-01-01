package policy

import (
	"fmt"
	"slices"
)

// Effect is the authorization meaning of a result. Values are ordered: a
// higher Effect is more restrictive, and layers combine by taking the highest.
// It encodes as "none", "allow", "require_approval" or "deny".
type Effect uint8

// The effects.
const (
	EffectNone            Effect = iota // no authorization meaning, or nothing matched; never permits
	EffectAllow                         // the operation may run once its obligations are met
	EffectRequireApproval               // the operation may run only with a matching approval
	EffectDeny                          // the operation must not run
)

// String returns the name of the effect.
func (e Effect) String() string {
	switch e {
	case EffectNone:
		return "none"
	case EffectAllow:
		return "allow"
	case EffectRequireApproval:
		return "require_approval"
	case EffectDeny:
		return "deny"
	default:
		return fmt.Sprintf("Effect(%d)", uint8(e))
	}
}

// MarshalText implements encoding.TextMarshaler. It fails for an unknown value.
func (e Effect) MarshalText() ([]byte, error) {
	if e > EffectDeny {
		return nil, fmt.Errorf("%w: unknown effect %d", ErrInvalidPolicy, uint8(e))
	}
	return []byte(e.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler. It fails for an unknown
// name.
func (e *Effect) UnmarshalText(text []byte) error {
	for x := EffectNone; x <= EffectDeny; x++ {
		if x.String() == string(text) {
			*e = x
			return nil
		}
	}
	return fmt.Errorf("%w: unknown effect %q", ErrInvalidPolicy, text)
}

// Obligation is an instruction the enforcer must carry out before (or while) it
// acts on a decision. An enforcer that does not know Type must refuse.
type Obligation struct {
	Type       string         `json:"type"`
	Parameters map[string]any `json:"parameters,omitempty"`
}

// Decision is the result of one evaluation. The zero Decision permits nothing.
// Its effect is readable, but only Permit answers "may I proceed".
type Decision struct {
	Effect      Effect       `json:"effect"`
	Results     []Result     `json:"results,omitempty"` // application results; several with collect_all
	Obligations []Obligation `json:"obligations,omitempty"`
	Advice      []Obligation `json:"advice,omitempty"` // may be ignored
	Reasons     []Reason     `json:"reasons,omitempty"`
	Revision    string       `json:"revision"` // digest of the compiled Set
}

// Permit returns nil only if the effect is EffectAllow and the type of every
// obligation is in handled. Otherwise it returns an error wrapping ErrDenied,
// ErrApprovalRequired or ErrUnhandledObligation. Advice is never an error.
func (d Decision) Permit(handled ...string) error { return d.permit(handled) }

// PermitApproved is Permit for an enforcer that has just consumed an approval
// for this exact operation: it accepts EffectRequireApproval as well as
// EffectAllow, and still checks every obligation, approval ones included.
func (d Decision) PermitApproved(handled ...string) error {
	if d.Effect == EffectRequireApproval {
		d.Effect = EffectAllow
	}
	return d.permit(handled)
}

func (d Decision) permit(handled []string) error {
	switch d.Effect {
	case EffectAllow:
	case EffectRequireApproval:
		return ErrApprovalRequired
	default:
		return ErrDenied
	}
	for _, o := range d.Obligations {
		if !slices.Contains(handled, o.Type) {
			return fmt.Errorf("%w: %q", ErrUnhandledObligation, o.Type)
		}
	}
	return nil
}

// Result is an application-defined outcome, such as {type: schedule}.
type Result struct {
	Type       string         `json:"type,omitempty"`
	Parameters map[string]any `json:"parameters,omitempty"`
}

// The texts of the reasons the engine gives on its own.
const (
	// ReasonNoMatch: no rule matched and no default applied.
	ReasonNoMatch = "no_match"
	// ReasonNoGrant: something matched, but no grant layer allowed.
	ReasonNoGrant = "no_grant"
)

// Reason says which rule contributed to a decision. Rule is "" for the default
// of a policy; Layer, Policy and Rule are all "" for a reason of the engine
// (ReasonNoMatch, ReasonNoGrant).
type Reason struct {
	Layer  string `json:"layer,omitempty"`
	Policy string `json:"policy,omitempty"`
	// PolicyDigest is the digest of that policy as compiled, parameter
	// overrides applied. It tells a change of this policy from a change of
	// another one.
	PolicyDigest string `json:"policy_digest,omitempty"`
	Rule         string `json:"rule,omitempty"`
	Effect       Effect `json:"effect"`
	Text         string `json:"text,omitempty"`
}
