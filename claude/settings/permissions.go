package settings

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// Mode is a permission mode: the value of permissions.defaultMode, an
// agent's permissionMode and the --permission-mode flag.
type Mode string

// Permission modes documented by Claude Code.
const (
	// ModeDefault prompts for anything not allowed by a rule.
	ModeDefault Mode = "default"
	// ModeManual is an alias for ModeDefault.
	ModeManual Mode = "manual"
	// ModeAcceptEdits also accepts file edits and common filesystem
	// commands in the working directories.
	ModeAcceptEdits Mode = "acceptEdits"
	// ModePlan reads and plans without editing.
	ModePlan Mode = "plan"
	// ModeAuto lets a classifier approve actions instead of prompting.
	// It is ignored in project and local settings, where Profile.Render
	// reports it as a default mode.
	ModeAuto Mode = "auto"
	// ModeDontAsk denies everything that would prompt.
	ModeDontAsk Mode = "dontAsk"
	// ModeBypassPermissions runs everything without asking. It is
	// ignored in project and local settings, where Profile.Render
	// reports it as a default mode.
	ModeBypassPermissions Mode = "bypassPermissions"
)

// valid reports whether m is empty or a documented mode.
func (m Mode) valid() bool {
	switch m {
	case "", ModeDefault, ModeManual, ModeAcceptEdits, ModePlan, ModeAuto, ModeDontAsk, ModeBypassPermissions:
		return true
	}
	return false
}

// PermissionRule is a permission rule: a tool name such as "Bash" or
// "mcp__github__get_issue", optionally followed by a specifier in
// parentheses, as in "Bash(git push *)" or "Read(//etc/**)". The rule
// must end at the closing parenthesis.
//
// Read and Edit specifiers use gitignore syntax: "//abs" is an absolute
// path, "~/p" is under the home directory, "/p" is relative to the
// settings file's root and "./p" or "p" to the working directory.
type PermissionRule string

// ParsePermissionRule checks that s is a well-formed rule and returns it.
// It returns an error wrapping [ErrRuleSyntax] if s is empty, has
// characters other than letters, digits, '_', '-', '.' and '*' in the
// tool name, holds a control character, or has an opening parenthesis
// without the rule ending at its closing one.
func ParsePermissionRule(s string) (PermissionRule, error) {
	if err := checkRuleSyntax(s); err != nil {
		return "", err
	}
	return PermissionRule(s), nil
}

// NewPermissionRule returns the rule for tool with specifier, or the bare
// tool rule when specifier is empty. It does not check the result; see
// [ParsePermissionRule].
func NewPermissionRule(tool, specifier string) PermissionRule {
	if specifier == "" {
		return PermissionRule(tool)
	}
	return PermissionRule(tool + "(" + specifier + ")")
}

// Tool returns the tool name: the rule up to its first '('.
func (r PermissionRule) Tool() string {
	tool, _, _ := strings.Cut(string(r), "(")
	return tool
}

// Specifier returns the text between the first '(' and the final ')',
// and whether the rule has parentheses at all.
func (r PermissionRule) Specifier() (string, bool) {
	_, rest, ok := strings.Cut(string(r), "(")
	if !ok {
		return "", false
	}
	return strings.TrimSuffix(rest, ")"), true
}

// checkRuleSyntax implements ParsePermissionRule.
func checkRuleSyntax(s string) error {
	if s == "" {
		return fmt.Errorf("%w: empty rule", ErrRuleSyntax)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: %q holds a control character", ErrRuleSyntax, s)
		}
	}
	tool, rest, hasSpec := strings.Cut(s, "(")
	if tool == "" {
		return fmt.Errorf("%w: %q has no tool name", ErrRuleSyntax, s)
	}
	for _, r := range tool {
		if !isAlnum(r) && r != '_' && r != '-' && r != '.' && r != '*' {
			return fmt.Errorf("%w: %q: tool name holds %q", ErrRuleSyntax, s, r)
		}
	}
	if hasSpec && !strings.HasSuffix(rest, ")") {
		return fmt.Errorf("%w: %q must end at the closing parenthesis", ErrRuleSyntax, s)
	}
	return nil
}

// ruleList names one of the permission rule lists.
type ruleList int

const (
	listAllow ruleList = iota
	listAsk
	listDeny
)

// checkRule reports problems with rule r in list.
func checkRule(ps *problems, p string, r PermissionRule, list ruleList) {
	if err := checkRuleSyntax(string(r)); err != nil {
		ps.add(p, err)
		return
	}
	tool := r.Tool()
	_, hasSpec := r.Specifier()
	if strings.HasPrefix(tool, "mcp__") && hasSpec {
		ps.addf(p, ErrRuleSyntax, "%q: an mcp__ rule with a specifier is skipped in settings files", r)
	}
	if list == listAllow && strings.Contains(tool, "*") {
		rest, isMCP := strings.CutPrefix(tool, "mcp__")
		server, toolPart, ok := strings.Cut(rest, "__")
		if !isMCP || !ok || server == "" || strings.Contains(server, "*") || toolPart == "" {
			ps.addf(p, ErrRuleSyntax, "%q: allow rules accept a tool-name glob only after mcp__<server>__", r)
		}
	}
}

// Permissions is the permissions object of a settings file. Rule lists
// from every settings scope are concatenated; Claude Code evaluates deny
// rules first, then ask, then allow.
//
// Keys without a typed field round-trip through Extra. Not safe for
// concurrent mutation.
type Permissions struct {
	// Allow lists rules for tool calls that run without asking.
	Allow []PermissionRule `json:"allow,omitempty"`
	// Ask lists rules for tool calls that always ask.
	Ask []PermissionRule `json:"ask,omitempty"`
	// Deny lists rules for tool calls that are refused.
	Deny []PermissionRule `json:"deny,omitempty"`
	// AdditionalDirectories adds working directories, like --add-dir.
	AdditionalDirectories []string `json:"additionalDirectories,omitempty"`
	// DefaultMode is the permission mode new sessions start in.
	DefaultMode Mode `json:"defaultMode,omitempty"`
	// DisableBypassPermissionsMode set to "disable" prevents
	// bypassPermissions mode.
	DisableBypassPermissionsMode string `json:"disableBypassPermissionsMode,omitempty"`
	// DenyInsteadOfPrompting denies tool calls that would wait on a
	// permission prompt, so an unattended session keeps working. User,
	// managed or --settings scope only (Claude Code 2.1.319 and later):
	// Profile.Render reports it in project and local settings.
	DenyInsteadOfPrompting *bool `json:"denyInsteadOfPrompting,omitempty"`
	// BlockReadsOutsideWorkingDirectories makes the file tools refuse
	// reads outside the working directories in every mode.
	BlockReadsOutsideWorkingDirectories *bool `json:"blockReadsOutsideWorkingDirectories,omitempty"`
	// BlockWritesOutsideWorkingDirectories makes the file tools refuse
	// writes outside the working directories in every mode.
	BlockWritesOutsideWorkingDirectories *bool `json:"blockWritesOutsideWorkingDirectories,omitempty"`

	// Extra holds every other key, such as disableAutoMode, as raw JSON.
	// It must not hold a typed key.
	Extra map[string]json.RawMessage `json:"-"`
}

// MarshalJSON encodes p with sorted keys, Extra included.
func (p Permissions) MarshalJSON() ([]byte, error) {
	type plain Permissions
	return jsonobj.Marshal((*plain)(&p), p.Extra)
}

// UnmarshalJSON decodes a permissions object; unknown keys go to Extra.
// It returns an error wrapping [ErrSyntax] for anything but an object of
// the documented shape.
func (p *Permissions) UnmarshalJSON(data []byte) error {
	type plain Permissions
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: permissions: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*p = Permissions(v)
	return nil
}

// validate reports problems with p at path at.
func (p *Permissions) validate(ps *problems, at string) {
	for i, r := range p.Allow {
		checkRule(ps, index(field(at, "allow"), i), r, listAllow)
	}
	for i, r := range p.Ask {
		checkRule(ps, index(field(at, "ask"), i), r, listAsk)
	}
	for i, r := range p.Deny {
		checkRule(ps, index(field(at, "deny"), i), r, listDeny)
	}
	for i, d := range p.AdditionalDirectories {
		if d == "" || strings.ContainsRune(d, 0) {
			ps.addf(index(field(at, "additionalDirectories"), i), ErrPath, "empty directory or NUL")
		}
	}
	if !p.DefaultMode.valid() {
		ps.addf(field(at, "defaultMode"), ErrInvalid, "unknown permission mode %q", p.DefaultMode)
	}
	if v := p.DisableBypassPermissionsMode; v != "" && v != "disable" {
		ps.addf(field(at, "disableBypassPermissionsMode"), ErrInvalid, "value %q, want \"disable\"", v)
	}
	checkExtra(ps, at, p.Extra, jsonobj.Keys[Permissions](), knownPermissionsKey)
}

// knownPermissionsKey reports whether k is a documented permissions key
// without a typed field.
func knownPermissionsKey(k string) bool {
	return k == "disableAutoMode"
}
