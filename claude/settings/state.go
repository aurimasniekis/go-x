package settings

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
	"github.com/aurimasniekis/go-x/hostexec"
)

// State is a patch for Claude Code's global state file,
// $CLAUDE_CONFIG_DIR/.claude.json. Claude Code writes that file itself
// (onboarding, per-project history, user MCP servers), so a State is
// deep-merged into it and never replaces it: keys it does not set
// survive.
//
// Most of its keys are not documented. They are typed here, marked
// Experimental, because unattended runs need them; they were verified
// against Claude Code 2.1.346 and may change.
//
// Keys without a typed field round-trip through Extra. The zero State
// sets nothing. Not safe for concurrent mutation.
type State struct {
	// HasCompletedOnboarding skips the first-run screens.
	//
	// Experimental: undocumented key, observed in Claude Code 2.1.346.
	HasCompletedOnboarding *bool `json:"hasCompletedOnboarding,omitempty"`

	// Theme is the theme chosen at first run, which skips the picker.
	//
	// Experimental: undocumented key, observed in Claude Code 2.1.346.
	Theme string `json:"theme,omitempty"`

	// Projects holds per-project state keyed by the project's real
	// absolute path: the repository root, or the folder itself outside a
	// repository. Symbolic links must be resolved (on macOS "/tmp" is
	// "/private/tmp"); see [State.ResolvePaths].
	Projects map[string]ProjectState `json:"projects,omitempty"`

	// LSPRecommendationDisabled turns off the mid-session dialog that
	// recommends language server plugins, which would stall an
	// unattended run.
	//
	// Experimental: undocumented key, read as `=== true` in Claude Code
	// 2.1.336 and later.
	LSPRecommendationDisabled *bool `json:"lspRecommendationDisabled,omitempty"`

	// CodeModeCaveatsAccepted records the Code Mode opt-in as accepted.
	// A session started with CLAUDE_CODE_EXPERIMENTAL_CODE_MODE set and
	// without it and CodeModeAutoModeCaveatAccepted waits at a dialog.
	//
	// Experimental: undocumented key of an experimental feature, read
	// from Claude Code 2.1.325.
	CodeModeCaveatsAccepted *bool `json:"codeModeCaveatsAcceptedV1,omitempty"`

	// CodeModeAutoModeCaveatAccepted records the Code Mode auto mode
	// caveat as accepted. See CodeModeCaveatsAccepted.
	//
	// Experimental: undocumented key of an experimental feature, read
	// from Claude Code 2.1.325.
	CodeModeAutoModeCaveatAccepted *bool `json:"codeModeAutoModeCaveatAcceptedV1,omitempty"`

	// AutoModeEnvSetup records the auto mode environment setup prompt
	// as dismissed, so it does not wait for an answer.
	//
	// Experimental: undocumented key, observed in Claude Code 2.1.346.
	AutoModeEnvSetup *AutoModeEnvSetup `json:"autoModeEnvSetup,omitempty"`

	// Extra holds every other key as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// AutoModeEnvSetup is the autoModeEnvSetup object of .claude.json. Keys
// without a typed field round-trip through Extra. Not safe for
// concurrent mutation.
type AutoModeEnvSetup struct {
	// Dismissed hides the auto mode environment setup prompt.
	Dismissed *bool `json:"dismissed,omitempty"`
	// Extra holds every other key, such as the prompt's counters, as
	// raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// MarshalJSON encodes a with sorted keys, Extra included.
func (a AutoModeEnvSetup) MarshalJSON() ([]byte, error) {
	type plain AutoModeEnvSetup
	return jsonobj.Marshal((*plain)(&a), a.Extra)
}

// UnmarshalJSON decodes an autoModeEnvSetup object; unknown keys go to
// Extra. It returns an error wrapping [ErrSyntax] for malformed input.
func (a *AutoModeEnvSetup) UnmarshalJSON(data []byte) error {
	type plain AutoModeEnvSetup
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: autoModeEnvSetup: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*a = AutoModeEnvSetup(v)
	return nil
}

// ProjectState is the state of one project in .claude.json.
//
// Keys without a typed field round-trip through Extra. Not safe for
// concurrent mutation.
type ProjectState struct {
	// HasTrustDialogAccepted trusts the folder without the workspace
	// trust dialog (documented in the MCP and permissions guides).
	HasTrustDialogAccepted *bool `json:"hasTrustDialogAccepted,omitempty"`
	// Extra holds every other key, such as the project's local
	// "mcpServers", as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// ParseState decodes a .claude.json document or patch. It returns an
// error wrapping [ErrSyntax] for malformed input.
func ParseState(data []byte) (*State, error) {
	var s State
	if err := s.UnmarshalJSON(data); err != nil {
		return nil, err
	}
	return &s, nil
}

// MarshalJSON encodes s with sorted keys, Extra included.
func (s State) MarshalJSON() ([]byte, error) {
	type plain State
	return jsonobj.Marshal((*plain)(&s), s.Extra)
}

// UnmarshalJSON decodes a state object; unknown keys go to Extra. It
// returns an error wrapping [ErrSyntax] for malformed input.
func (s *State) UnmarshalJSON(data []byte) error {
	type plain State
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: state: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*s = State(v)
	return nil
}

// MarshalJSON encodes p with sorted keys, Extra included.
func (p ProjectState) MarshalJSON() ([]byte, error) {
	type plain ProjectState
	return jsonobj.Marshal((*plain)(&p), p.Extra)
}

// UnmarshalJSON decodes a project state object; unknown keys go to
// Extra. It returns an error wrapping [ErrSyntax] for malformed input.
func (p *ProjectState) UnmarshalJSON(data []byte) error {
	type plain ProjectState
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: project state: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*p = ProjectState(v)
	return nil
}

// UnattendedState returns the state that lets an interactive session
// start without a person: onboarding done, the "dark" theme chosen, the
// language server recommendation off, the auto mode environment setup
// prompt dismissed, and each trusted directory trusted. Trusted paths
// must be real absolute paths on the target, as [State.ResolvePaths]
// returns them; Profile.Render rejects others.
//
// Runs in -p mode skip the trust dialog and need none of this, but it
// does no harm there. It relies on Experimental keys; verified against
// Claude Code 2.1.346.
func UnattendedState(trusted ...string) State {
	s := State{
		HasCompletedOnboarding:    new(true),
		Theme:                     "dark",
		LSPRecommendationDisabled: new(true),
		AutoModeEnvSetup:          &AutoModeEnvSetup{Dismissed: new(true)},
	}
	for _, dir := range trusted {
		if s.Projects == nil {
			s.Projects = map[string]ProjectState{}
		}
		s.Projects[dir] = ProjectState{HasTrustDialogAccepted: new(true)}
	}
	return s
}

// ResolvePaths returns a copy of s whose Projects keys are resolved with
// h.RealPath on the target, so trust lands on the path Claude Code looks
// up. A nil h means this machine. It returns the first error, wrapping
// fs.ErrNotExist for a missing directory. Two keys that resolve to the
// same path are merged, the later key (in sorted order) winning.
func (s State) ResolvePaths(ctx context.Context, h *hostexec.Host) (State, error) {
	h = hostOrLocal(h)
	out := s.clone()
	if len(s.Projects) == 0 {
		return out, nil
	}
	out.Projects = make(map[string]ProjectState, len(s.Projects))
	for _, k := range sortedKeys(s.Projects) {
		resolved, err := h.RealPath(ctx, k)
		if err != nil {
			return State{}, fmt.Errorf("settings: resolve project %s: %w", k, err)
		}
		p := s.Projects[k]
		out.Projects[resolved] = mergeProjectState(out.Projects[resolved], &p)
	}
	return out, nil
}

// validate reports problems with s at path at.
func (s *State) validate(ps *problems, at string) {
	for _, k := range sortedKeys(s.Projects) {
		if !validAbsPath(k) {
			ps.addf(field(field(at, "projects"), k), ErrPath, "project key %q must be a clean absolute path", k)
		}
		p := s.Projects[k]
		checkExtra(ps, field(field(at, "projects"), k), p.Extra, jsonobj.Keys[ProjectState](), nil)
	}
	checkExtra(ps, at, s.Extra, jsonobj.Keys[State](), nil)
}

// empty reports whether s sets nothing.
func (s *State) empty() bool {
	return s.HasCompletedOnboarding == nil && s.Theme == "" && len(s.Projects) == 0 &&
		s.LSPRecommendationDisabled == nil && s.CodeModeCaveatsAccepted == nil &&
		s.CodeModeAutoModeCaveatAccepted == nil && s.AutoModeEnvSetup == nil && len(s.Extra) == 0
}

// clone returns a deep copy of s.
func (s *State) clone() State {
	var out State
	mergeState(&out, s)
	return out
}

// mergeState merges src into dst: set values win, objects merge.
func mergeState(dst, src *State) {
	setPtr(&dst.HasCompletedOnboarding, src.HasCompletedOnboarding)
	setString(&dst.Theme, src.Theme)
	for _, k := range sortedKeys(src.Projects) {
		if dst.Projects == nil {
			dst.Projects = map[string]ProjectState{}
		}
		p := src.Projects[k]
		dst.Projects[k] = mergeProjectState(dst.Projects[k], &p)
	}
	setPtr(&dst.LSPRecommendationDisabled, src.LSPRecommendationDisabled)
	setPtr(&dst.CodeModeCaveatsAccepted, src.CodeModeCaveatsAccepted)
	setPtr(&dst.CodeModeAutoModeCaveatAccepted, src.CodeModeAutoModeCaveatAccepted)
	if src.AutoModeEnvSetup != nil {
		if dst.AutoModeEnvSetup == nil {
			dst.AutoModeEnvSetup = &AutoModeEnvSetup{}
		}
		setPtr(&dst.AutoModeEnvSetup.Dismissed, src.AutoModeEnvSetup.Dismissed)
		dst.AutoModeEnvSetup.Extra = jsonobj.MergeMaps(dst.AutoModeEnvSetup.Extra, src.AutoModeEnvSetup.Extra)
	}
	dst.Extra = jsonobj.MergeMaps(dst.Extra, src.Extra)
}

// mergeProjectState returns dst with src merged in.
func mergeProjectState(dst ProjectState, src *ProjectState) ProjectState {
	setPtr(&dst.HasTrustDialogAccepted, src.HasTrustDialogAccepted)
	dst.Extra = jsonobj.MergeMaps(dst.Extra, src.Extra)
	return dst
}

// hostOrLocal returns h, or a Host for this machine when h is nil.
func hostOrLocal(h *hostexec.Host) *hostexec.Host {
	if h == nil {
		return hostexec.Local()
	}
	return h
}
