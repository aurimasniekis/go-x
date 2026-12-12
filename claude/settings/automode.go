package settings

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// AutoModeDefaults is the entry that keeps the auto mode classifier's
// built-in rules in an [AutoMode] list. A list without it replaces them.
const AutoModeDefaults = "$defaults"

// AutoMode is the autoMode setting: prose rules for the auto mode
// classifier. Lists from every scope are concatenated. Read from user,
// managed and --settings scope only; Profile.Render reports it in
// project and local settings.
//
// Keys without a typed field round-trip through Extra. Not safe for
// concurrent mutation.
type AutoMode struct {
	// Environment describes trusted repositories, buckets and domains.
	Environment []string `json:"environment,omitempty"`
	// Allow lists actions the classifier allows.
	Allow []string `json:"allow,omitempty"`
	// SoftDeny lists actions the classifier blocks unless the user asked
	// for them.
	SoftDeny []string `json:"soft_deny,omitempty"`
	// HardDeny lists actions the classifier always blocks.
	HardDeny []string `json:"hard_deny,omitempty"`
	// ClassifyAllShell sends every shell command through the classifier.
	ClassifyAllShell *bool `json:"classifyAllShell,omitempty"`
	// Extra holds every other key as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// MarshalJSON encodes a with sorted keys, Extra included.
func (a AutoMode) MarshalJSON() ([]byte, error) {
	type plain AutoMode
	return jsonobj.Marshal((*plain)(&a), a.Extra)
}

// UnmarshalJSON decodes an autoMode object; unknown keys go to Extra. It
// returns an error wrapping [ErrSyntax] for malformed input.
func (a *AutoMode) UnmarshalJSON(data []byte) error {
	type plain AutoMode
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: autoMode: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*a = AutoMode(v)
	return nil
}

// validate reports problems with a at path at.
func (a *AutoMode) validate(ps *problems, at string) {
	if a == nil {
		return
	}
	lists := []struct {
		name string
		list []string
	}{{"environment", a.Environment}, {"allow", a.Allow}, {"soft_deny", a.SoftDeny}, {"hard_deny", a.HardDeny}}
	for _, l := range lists {
		if i := slices.Index(l.list, ""); i >= 0 {
			ps.addf(index(field(at, l.name), i), ErrInvalid, "empty rule")
		}
	}
	checkExtra(ps, at, a.Extra, jsonobj.Keys[AutoMode](), nil)
}
