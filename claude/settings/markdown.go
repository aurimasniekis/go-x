package settings

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings/internal/frontmatter"
	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// Markdown definitions (agents, skills, commands, output styles and
// rules) render as a YAML frontmatter block followed by the body. The
// typed keys come first in a fixed order, then the Frontmatter map's
// keys sorted; zero values are left out. Values are written as JSON,
// which YAML reads unchanged. Frontmatter keys must be letters, digits,
// '_' and '-', and must not repeat a typed key.

// Agent is a subagent definition: agents/<Name>.md in a config or
// project .claude directory. The zero Agent is invalid: Name and
// Description are required.
type Agent struct {
	// Name identifies the agent and names its file: at most 256
	// characters, no ':' or '/', not starting with '-'.
	Name string
	// Description says when Claude should delegate to the agent.
	Description string
	// Tools limits the tools the agent can use; nil inherits all.
	Tools []string
	// DisallowedTools removes tools from the inherited or listed ones.
	DisallowedTools []string
	// Model is an alias, a full model name or "inherit".
	Model string
	// PermissionMode is the agent's permission mode.
	PermissionMode Mode
	// MaxTurns caps the agent's turns; zero means no limit.
	MaxTurns int
	// Skills are preloaded into the agent's context.
	Skills []string
	// MCPServers adds servers: each entry is a JSON string naming a
	// configured server or an object {"name": {definition}}.
	MCPServers []json.RawMessage
	// Hooks are scoped to the agent.
	Hooks Hooks
	// Memory is the persistent memory scope: "user", "project" or
	// "local".
	Memory string
	// Effort is "low", "medium", "high", "xhigh" or "max".
	Effort string
	// Isolation "worktree" runs the agent in a temporary git worktree.
	Isolation string
	// Color is the display color: red, blue, green, yellow, purple,
	// orange, pink or cyan.
	Color string
	// InitialPrompt is submitted first when the agent runs as the main
	// session agent.
	InitialPrompt string
	// Background keeps the agent in the background.
	Background bool
	// OmitClaudeMD starts the agent without CLAUDE.md files.
	OmitClaudeMD bool
	// Frontmatter holds other frontmatter keys, written after the typed
	// ones.
	Frontmatter map[string]any
	// Prompt is the system prompt: the file's body.
	Prompt string
}

// Render returns the agent file. It returns the validation problems
// (see [Problems]) if a is invalid.
func (a Agent) Render() ([]byte, error) {
	var ps problems
	a.validate(&ps, "")
	if err := ps.err(); err != nil {
		return nil, err
	}
	return a.render()
}

// render encodes a without validating it.
func (a *Agent) render() ([]byte, error) {
	var b fieldList
	b.str("name", a.Name)
	b.str("description", a.Description)
	b.list("tools", a.Tools)
	b.list("disallowedTools", a.DisallowedTools)
	b.str("model", a.Model)
	b.str("permissionMode", string(a.PermissionMode))
	b.num("maxTurns", a.MaxTurns)
	b.list("skills", a.Skills)
	if len(a.MCPServers) > 0 {
		b.add("mcpServers", a.MCPServers)
	}
	if len(a.Hooks) > 0 {
		b.add("hooks", a.Hooks)
	}
	b.str("memory", a.Memory)
	b.str("effort", a.Effort)
	b.str("isolation", a.Isolation)
	b.str("color", a.Color)
	b.str("initialPrompt", a.InitialPrompt)
	b.flag("background", a.Background)
	b.flag("omitClaudeMd", a.OmitClaudeMD)
	return b.render(a.Frontmatter, a.Prompt)
}

// validate reports problems with a at path at.
func (a *Agent) validate(ps *problems, at string) {
	switch {
	case a.Name == "":
		ps.addf(field(at, "name"), ErrInvalid, "agent name is required")
	case len(a.Name) > 256 || strings.Contains(a.Name, ":") || !fileNameOK(a.Name):
		ps.addf(field(at, "name"), ErrInvalid, "invalid agent name %q: at most 256 characters, no ':' or '/', not starting with '-'", a.Name)
	}
	if strings.TrimSpace(a.Description) == "" {
		ps.addf(field(at, "description"), ErrInvalid, "agent description is required")
	}
	if !a.PermissionMode.valid() {
		ps.addf(field(at, "permissionMode"), ErrInvalid, "unknown permission mode %q", a.PermissionMode)
	}
	if a.MaxTurns < 0 {
		ps.addf(field(at, "maxTurns"), ErrInvalid, "negative maxTurns %d", a.MaxTurns)
	}
	oneOf(ps, field(at, "memory"), a.Memory, "user", "project", "local")
	oneOf(ps, field(at, "effort"), a.Effort, "low", "medium", "high", "xhigh", "max")
	oneOf(ps, field(at, "isolation"), a.Isolation, "worktree")
	oneOf(ps, field(at, "color"), a.Color, "red", "blue", "green", "yellow", "purple", "orange", "pink", "cyan")
	for i, s := range a.MCPServers {
		var v any
		if json.Unmarshal(s, &v) != nil {
			ps.addf(index(field(at, "mcpServers"), i), ErrSyntax, "not valid JSON")
			continue
		}
		switch v.(type) {
		case string, map[string]any:
		default:
			ps.addf(index(field(at, "mcpServers"), i), ErrInvalid, "want a server name or an object")
		}
	}
	a.Hooks.validate(ps, field(at, "hooks"))
	checkFrontmatter(ps, at, a.Frontmatter, "name", "description", "tools", "disallowedTools", "model",
		"permissionMode", "maxTurns", "skills", "mcpServers", "hooks", "memory", "effort", "isolation",
		"color", "initialPrompt", "background", "omitClaudeMd")
}

// Skill is a skill: skills/<Name>/SKILL.md plus supporting files. The
// zero Skill is invalid: Name is required.
type Skill struct {
	// Name names the skill directory, and the frontmatter name: lowercase
	// letters, digits and '-'.
	Name string
	// Description says what the skill does and when to use it.
	Description string
	// WhenToUse adds trigger phrases or example requests.
	WhenToUse string
	// ArgumentHint is shown during autocomplete.
	ArgumentHint string
	// Model is the model for the turn when the skill runs with /name.
	Model string
	// AllowedTools run without asking while the skill is active.
	AllowedTools []string
	// DisableModelInvocation keeps Claude from loading the skill itself.
	DisableModelInvocation bool
	// UserInvocable set to false hides the skill from the / menu.
	UserInvocable *bool
	// Paths are globs of files that activate the skill.
	Paths []string
	// Hooks are scoped to the skill.
	Hooks Hooks
	// Frontmatter holds other frontmatter keys, written after the typed
	// ones.
	Frontmatter map[string]any
	// Body is the skill's instructions.
	Body string
	// Files are supporting files, such as scripts (Mode 0o755) or
	// references, by clean relative slash path inside the skill
	// directory. "SKILL.md" is reserved; Apply must be ApplyReplace.
	Files map[string]File
}

// Render returns the SKILL.md file. Files are not included. It returns
// the validation problems (see [Problems]) if s is invalid.
func (s Skill) Render() ([]byte, error) {
	var ps problems
	s.validate(&ps, "")
	if err := ps.err(); err != nil {
		return nil, err
	}
	return s.render()
}

// render encodes s without validating it.
func (s *Skill) render() ([]byte, error) {
	var b fieldList
	b.str("name", s.Name)
	b.str("description", s.Description)
	b.str("when_to_use", s.WhenToUse)
	b.str("argument-hint", s.ArgumentHint)
	b.str("model", s.Model)
	b.list("allowed-tools", s.AllowedTools)
	b.flag("disable-model-invocation", s.DisableModelInvocation)
	if s.UserInvocable != nil {
		b.add("user-invocable", *s.UserInvocable)
	}
	b.list("paths", s.Paths)
	if len(s.Hooks) > 0 {
		b.add("hooks", s.Hooks)
	}
	return b.render(s.Frontmatter, s.Body)
}

// validate reports problems with s at path at.
func (s *Skill) validate(ps *problems, at string) {
	if !skillNameOK(s.Name) {
		ps.addf(field(at, "name"), ErrInvalid, "invalid skill name %q: lowercase letters, digits and '-'", s.Name)
	}
	s.Hooks.validate(ps, field(at, "hooks"))
	for _, p := range sortedKeys(s.Files) {
		if !validRelPath(p) || p == "SKILL.md" {
			ps.addf(field(field(at, "files"), p), ErrPath, "supporting file path %q must be clean, relative and not SKILL.md", p)
		}
		if s.Files[p].Apply != ApplyReplace {
			ps.addf(field(field(at, "files"), p), ErrInvalid, "supporting files are replaced whole, not %s", s.Files[p].Apply)
		}
	}
	checkFrontmatter(ps, at, s.Frontmatter, "name", "description", "when_to_use", "argument-hint", "model",
		"allowed-tools", "disable-model-invocation", "user-invocable", "paths", "hooks")
}

// skillNameOK reports whether s is lowercase letters, digits and '-'.
func skillNameOK(s string) bool {
	if s == "" || strings.HasPrefix(s, "-") || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// Command is a custom slash command: commands/<Name>.md. Name may hold
// '/' to place the file in a subdirectory. The zero Command is invalid:
// Name is required.
type Command struct {
	// Name is the file name without ".md", a clean relative path.
	Name string
	// Description is shown in the / menu.
	Description string
	// ArgumentHint is shown during autocomplete.
	ArgumentHint string
	// Model is the model for the turn.
	Model string
	// AllowedTools run without asking while the command runs.
	AllowedTools []string
	// Frontmatter holds other frontmatter keys, written after the typed
	// ones.
	Frontmatter map[string]any
	// Body is the prompt.
	Body string
}

// Render returns the command file. It returns the validation problems
// (see [Problems]) if c is invalid.
func (c Command) Render() ([]byte, error) {
	var ps problems
	c.validate(&ps, "")
	if err := ps.err(); err != nil {
		return nil, err
	}
	return c.render()
}

// render encodes c without validating it.
func (c *Command) render() ([]byte, error) {
	var b fieldList
	b.str("description", c.Description)
	b.str("argument-hint", c.ArgumentHint)
	b.str("model", c.Model)
	b.list("allowed-tools", c.AllowedTools)
	return b.render(c.Frontmatter, c.Body)
}

// validate reports problems with c at path at.
func (c *Command) validate(ps *problems, at string) {
	if !validRelPath(c.Name) || strings.HasSuffix(c.Name, ".md") {
		ps.addf(field(at, "name"), ErrPath, "invalid command name %q: a clean relative path without .md", c.Name)
	}
	checkFrontmatter(ps, at, c.Frontmatter, "description", "argument-hint", "model", "allowed-tools")
}

// OutputStyle is an output style: output-styles/<Name>.md, selected with
// the outputStyle setting. The zero OutputStyle is invalid: Name is
// required.
type OutputStyle struct {
	// Name names the file and the style.
	Name string
	// Description is shown in the /config picker.
	Description string
	// KeepCodingInstructions keeps Claude Code's software engineering
	// instructions alongside the style.
	KeepCodingInstructions bool
	// Body is the style's instructions.
	Body string
}

// Render returns the output style file. It returns the validation
// problems (see [Problems]) if o is invalid.
func (o OutputStyle) Render() ([]byte, error) {
	var ps problems
	o.validate(&ps, "")
	if err := ps.err(); err != nil {
		return nil, err
	}
	return o.render()
}

// render encodes o without validating it.
func (o *OutputStyle) render() ([]byte, error) {
	var b fieldList
	b.str("name", o.Name)
	b.str("description", o.Description)
	b.flag("keep-coding-instructions", o.KeepCodingInstructions)
	return b.render(nil, o.Body)
}

// validate reports problems with o at path at.
func (o *OutputStyle) validate(ps *problems, at string) {
	if !fileNameOK(o.Name) {
		ps.addf(field(at, "name"), ErrPath, "invalid output style name %q", o.Name)
	}
}

// RuleFile is a memory rule: rules/<Name>.md. Name may hold '/' for
// subdirectories. A rule with Paths loads only when Claude works on
// matching files; without, it always loads. The zero RuleFile is
// invalid: Name is required.
type RuleFile struct {
	// Name is the file name without ".md", a clean relative path.
	Name string
	// Paths are glob patterns relative to the project.
	Paths []string
	// Body is the instructions.
	Body string
}

// Render returns the rule file. It returns the validation problems (see
// [Problems]) if r is invalid.
func (r RuleFile) Render() ([]byte, error) {
	var ps problems
	r.validate(&ps, "")
	if err := ps.err(); err != nil {
		return nil, err
	}
	return r.render()
}

// render encodes r without validating it.
func (r *RuleFile) render() ([]byte, error) {
	var b fieldList
	b.list("paths", r.Paths)
	return b.render(nil, r.Body)
}

// validate reports problems with r at path at.
func (r *RuleFile) validate(ps *problems, at string) {
	if !validRelPath(r.Name) || strings.HasSuffix(r.Name, ".md") {
		ps.addf(field(at, "name"), ErrPath, "invalid rule name %q: a clean relative path without .md", r.Name)
	}
	if i := slices.Index(r.Paths, ""); i >= 0 {
		ps.addf(index(field(at, "paths"), i), ErrInvalid, "empty glob")
	}
}

// fieldList builds frontmatter fields, skipping zero values.
type fieldList struct {
	fields []frontmatter.Field
}

func (b *fieldList) add(k string, v any) {
	b.fields = append(b.fields, frontmatter.Field{Key: k, Value: v})
}

func (b *fieldList) str(k, v string) {
	if v != "" {
		b.add(k, v)
	}
}

func (b *fieldList) list(k string, v []string) {
	if len(v) > 0 {
		b.add(k, v)
	}
}

func (b *fieldList) num(k string, v int) {
	if v != 0 {
		b.add(k, v)
	}
}

func (b *fieldList) flag(k string, v bool) {
	if v {
		b.add(k, true)
	}
}

// render appends extra's keys, sorted, and renders the file.
func (b *fieldList) render(extra map[string]any, body string) ([]byte, error) {
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		b.add(k, extra[k])
	}
	out, err := frontmatter.Render(b.fields, body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return out, nil
}

// oneOf reports v at p unless it is empty or one of allowed.
func oneOf(ps *problems, p, v string, allowed ...string) {
	if v != "" && !slices.Contains(allowed, v) {
		ps.addf(p, ErrInvalid, "value %q, want one of %s", v, strings.Join(allowed, ", "))
	}
}

// checkFrontmatter reports Frontmatter keys that repeat a typed key
// (ErrConflict), are not letters, digits, '_' and '-', or hold values
// that do not encode as JSON.
func checkFrontmatter(ps *problems, at string, fm map[string]any, typed ...string) {
	fp := field(at, "frontmatter")
	for _, k := range slices.Sorted(maps.Keys(fm)) {
		switch {
		case slices.Contains(typed, k):
			ps.addf(field(fp, k), ErrConflict, "key %q is a typed field", k)
		case !frontmatterKeyOK(k):
			ps.addf(field(fp, k), ErrInvalid, "invalid key %q", k)
		}
		if _, err := jsonobj.Encode(fm[k]); err != nil {
			ps.addf(field(fp, k), ErrInvalid, "value does not encode as JSON")
		}
	}
}

// frontmatterKeyOK reports whether k is letters, digits, '_' and '-'.
func frontmatterKeyOK(k string) bool {
	return k != "" && strings.IndexFunc(k, func(r rune) bool { return !isAlnum(r) && r != '_' && r != '-' }) < 0
}
