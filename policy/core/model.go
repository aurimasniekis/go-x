package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
)

// APIVersion is the version of the policy format.
const APIVersion = "policy/v1"

// Set is the policies an application evaluates together, as ordered layers.
// The application builds it; a policy cannot choose its own layer.
type Set struct {
	Layers []Layer `json:"layers"`
}

// Mode says what a layer may do.
type Mode string

// The layer modes.
const (
	// Guard layers can only restrict: their deny and require_approval count,
	// their allow grants nothing.
	Guard Mode = "guard"
	// Grant layers can allow. A set allows only if a grant layer does.
	Grant Mode = "grant"
)

// Layer is a named group of policies with one mode. A set with typed results
// has exactly one layer, whose mode has no effect.
type Layer struct {
	Name     string   `json:"name"`
	Mode     Mode     `json:"mode"`
	Policies []Policy `json:"policies"`
}

// Strategy says how the rules of a policy combine.
type Strategy string

// The strategies. The empty Strategy is DenyOverrides.
const (
	DenyOverrides   Strategy = "deny_overrides"   // deny, else error, else require_approval, else allow
	AllowOverrides  Strategy = "allow_overrides"  // allow, else error, else require_approval, else deny
	FirstApplicable Strategy = "first_applicable" // the first rule that matches or fails decides
	HighestPriority Strategy = "highest_priority" // the highest priority with a match or failure decides
	CollectAll      Strategy = "collect_all"      // every match; typed results only
)

// Policy is a list of rules. Go values, JSON and YAML all describe this one
// model. Compile copies what it needs, so later changes have no effect.
type Policy struct {
	APIVersion  string            `json:"apiVersion,omitempty"` // "" means APIVersion
	ID          string            `json:"id"`
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Version     string            `json:"version,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Disabled    bool              `json:"disabled,omitzero"` // compiled, then skipped
	Strategy    Strategy          `json:"strategy,omitempty"`
	Params      map[string]any    `json:"params,omitempty"` // constants, visible as params.<name>
	Rules       []Rule            `json:"rules,omitempty"`
	Default     *RuleResult       `json:"default,omitempty"` // applies when no rule matched
}

// Rule is one condition and its result.
type Rule struct {
	ID          string     `json:"id"`
	Description string     `json:"description,omitempty"`
	Priority    int        `json:"priority,omitzero"` // only with HighestPriority
	Disabled    bool       `json:"disabled,omitzero"` // compiled, then skipped
	When        string     `json:"when,omitempty"`    // a bool expression; "" always matches
	Result      RuleResult `json:"result,omitzero"`
}

// RuleResult is what a matching rule gives: either an effect with obligations
// and advice, or a typed application result with parameters.
type RuleResult struct {
	Effect      Effect            `json:"effect,omitzero"`
	Reason      string            `json:"reason,omitempty"` // fixed text, shown in decisions
	Type        string            `json:"type,omitempty"`
	Parameters  map[string]any    `json:"parameters,omitempty"`
	Compute     map[string]string `json:"compute,omitempty"` // parameter name to expression
	Obligations []Obligation      `json:"obligations,omitempty"`
	Advice      []Obligation      `json:"advice,omitempty"`
}

// Canonical returns the policy as compact JSON with sorted keys, with the
// defaults of APIVersion and Strategy filled in. It returns an error wrapping
// ErrInvalidPolicy for values JSON cannot hold.
func (p Policy) Canonical() ([]byte, error) {
	if p.APIVersion == "" {
		p.APIVersion = APIVersion
	}
	if p.Strategy == "" {
		p.Strategy = DenyOverrides
	}
	return canonicalJSON(p)
}

// Digest returns "sha256:" and the hex SHA-256 of the canonical form. The same
// policy has the same digest however it was written.
func (p Policy) Digest() (string, error) {
	b, err := p.Canonical()
	if err != nil {
		return "", err
	}
	return digest(b), nil
}

// Digest returns "sha256:" and the hex SHA-256 of the layers and the canonical
// form of their policies.
func (s Set) Digest() (string, error) {
	type layer struct {
		Name     string           `json:"name"`
		Mode     Mode             `json:"mode"`
		Policies []jsontext.Value `json:"policies"`
	}
	layers := make([]layer, len(s.Layers))
	for i, l := range s.Layers {
		layers[i] = layer{Name: l.Name, Mode: l.Mode, Policies: make([]jsontext.Value, len(l.Policies))}
		for j := range l.Policies {
			b, err := l.Policies[j].Canonical()
			if err != nil {
				return "", err
			}
			layers[i].Policies[j] = b
		}
	}
	b, err := canonicalJSON(layers)
	if err != nil {
		return "", err
	}
	return digest(b), nil
}

func canonicalJSON(v any) ([]byte, error) {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err == nil {
		value := jsontext.Value(b)
		if err = value.Canonicalize(); err == nil {
			return value, nil
		}
	}
	return nil, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}
