package settings

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// SettingSource is a settings file scope that --setting-sources selects.
type SettingSource string

// Setting sources.
const (
	// SourceUser is $CLAUDE_CONFIG_DIR/settings.json.
	SourceUser SettingSource = "user"
	// SourceProject is <project>/.claude/settings.json.
	SourceProject SettingSource = "project"
	// SourceLocal is <project>/.claude/settings.local.json.
	SourceLocal SettingSource = "local"
)

// Scope is one set of configuration files: the user scope (the config
// directory) or a project's .claude directory. The zero Scope writes
// nothing.
type Scope struct {
	// Settings becomes settings.json, written with [ApplyOwnKeys] so keys
	// Claude Code keeps there survive. Nil writes no settings file.
	Settings *Settings
	// ClaudeMD becomes CLAUDE.md: instructions loaded into every session.
	ClaudeMD string
	// Rules become rules/<Name>.md.
	Rules []RuleFile
	// Agents become agents/<Name>.md.
	Agents []Agent
	// Commands become commands/<Name>.md.
	Commands []Command
	// Skills become skills/<Name>/SKILL.md plus their Files.
	Skills []Skill
	// OutputStyles become output-styles/<Name>.md.
	OutputStyles []OutputStyle
	// Files are any other files, by clean relative slash path inside the
	// scope's directory (the config directory, or the project's .claude
	// directory). They must not collide with generated files.
	Files map[string]File
}

// ProjectScope is the configuration of a project directory
// ([Layout.WorkDir]). Its Scope files go under .claude/, except ClaudeMD,
// which becomes CLAUDE.md at the project root.
//
// Project files are written whole and owned by [Apply]: a ClaudeMD or MCP
// replaces a CLAUDE.md or .mcp.json the repository tracks, and dropping
// it later deletes the file. Settings and LocalSettings set their
// top-level keys only, but each replaces the repository's value of that
// key whole: a Permissions here replaces the project's permissions
// object rather than adding rules to it.
type ProjectScope struct {
	Scope
	// LocalSettings becomes .claude/settings.local.json ([ApplyOwnKeys]).
	LocalSettings *Settings
	// MCP becomes .mcp.json, replacing the repository's. Nil writes none.
	MCP *MCPConfig
}

// Profile is everything one launch of Claude Code needs: configuration
// files, launch flags, global state, credentials and environment. It is
// plain data: build it as a literal, layer it with [MergeProfiles] and
// turn it into files and a [Launch] with [Profile.Render].
//
// The zero Profile renders an empty config tree and a Launch that only
// sets CLAUDE_CONFIG_DIR. A Profile is not safe for concurrent mutation.
// Encoding a Profile as JSON leaves out Auth and SecretEnv, and printing
// one redacts their values.
type Profile struct {
	// User is the user scope, written to the config directory.
	User Scope
	// Project, when set, is written to the work directory.
	Project *ProjectScope
	// Session becomes launch/settings.json and is passed with --settings:
	// above user, project and local settings, and read-only for Claude
	// Code. Some keys are refused there (prependPlugins, managed keys).
	Session *Settings
	// MCP becomes launch/mcp.json and is passed with --mcp-config, unless
	// it is empty.
	MCP MCPConfig
	// StrictMCP passes --strict-mcp-config: MCP servers from settings
	// and .mcp.json files do not load, only those from MCP. Plugins
	// installed in the config directory still load; use a new ConfigDir
	// to keep them out.
	StrictMCP bool
	// SettingSources passes --setting-sources with these scopes. Nil
	// leaves the flag out (all scopes load).
	SettingSources []SettingSource
	// NoFileSettings passes --setting-sources "": no user, project or
	// local settings file loads. It conflicts with SettingSources. It
	// does not isolate the launch: plugins installed in the config
	// directory still load, so use a new ConfigDir for that.
	NoFileSettings bool
	// SystemPrompt becomes launch/system-prompt.md, appended to the
	// default system prompt (--append-system-prompt-file).
	SystemPrompt string
	// ReplaceSystemPrompt makes SystemPrompt replace the default system
	// prompt (--system-prompt-file).
	ReplaceSystemPrompt bool
	// AddDirs are passed with --add-dir: more working directories, as
	// absolute paths on the target. Interactive sessions need them
	// trusted too (see [UnattendedState]).
	AddDirs []string
	// PluginDirs are passed with --plugin-dir: plugins for this session,
	// as absolute paths on the target.
	PluginDirs []string
	// State is merged into .claude.json in the config directory.
	State State
	// Auth is the credential, delivered through Launch.SecretEnv only.
	Auth Auth `json:"-"`
	// Env adds non-secret process environment variables, such as
	// DISABLE_AUTOUPDATER. Unlike Settings.Env it is not written to a
	// file. Credentials belong in Auth, and CLAUDE_CONFIG_DIR is set by
	// Render.
	Env map[string]string
	// SecretEnv adds secret environment variables other than the
	// credential, such as the tokens MCP servers reference as ${NAME}.
	// Like Auth, they go to Launch.SecretEnv only. The credential
	// variables belong in Auth, CLAUDE_CONFIG_DIR is set by Render, and
	// a name must not also be in Env ([ErrConflict]).
	SecretEnv Secrets `json:"-"`
}

// Secrets are environment variables that hold secrets, by name.
// String, GoString and LogValue redact every value, so Secrets are safe
// to print and log.
type Secrets map[string]string

// String returns the names, sorted, with their values redacted.
func (s Secrets) String() string {
	var b strings.Builder
	b.WriteString("settings.Secrets{")
	for i, k := range sortedKeys(s) {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(k + ":<redacted>")
	}
	b.WriteString("}")
	return b.String()
}

// GoString is like String, so %#v redacts too.
func (s Secrets) GoString() string { return s.String() }

// LogValue returns the names without their values.
func (s Secrets) LogValue() slog.Value { return slog.StringValue(s.String()) }

// Layout says where the configuration lives on the target: absolute,
// clean slash paths (package path, not path/filepath), so a profile can
// be rendered on one system for another.
//
// Use real paths: Claude Code keys trust by real path, and on macOS
// "/tmp" is "/private/tmp". [State.ResolvePaths] and hostexec's
// Host.RealPath resolve them.
type Layout struct {
	// ConfigDir becomes CLAUDE_CONFIG_DIR. Required.
	ConfigDir string
	// WorkDir is the project directory the session runs in. Required
	// when the profile has a Project.
	WorkDir string
}

// Bundle is a rendered profile.
type Bundle struct {
	// Config holds the files of the config directory: write it with
	// Apply to Layout.ConfigDir.
	Config *Tree
	// Project holds the files of the work directory: write it with Apply
	// to Layout.WorkDir. It is set whenever Layout has a WorkDir, and is
	// empty when the profile has no Project, so applying it removes what
	// an earlier profile's Project wrote there. It is nil when Layout has
	// no WorkDir.
	Project *Tree
	// Launch holds the flags and environment to start Claude Code with.
	Launch Launch
	// Warnings lists the problems Render accepted instead of failing, in
	// the order found: with [AllowUnknown], the settings keys and hook
	// events this package does not know. Nil otherwise.
	Warnings []*ValidationError
}

// RenderOption changes how [Profile.Render] passes configuration.
type RenderOption func(*renderOptions)

// renderOptions holds the RenderOption settings.
type renderOptions struct {
	inline       bool
	allowUnknown bool
}

// AllowUnknown makes Render accept settings keys and hook events this
// package does not know ([ErrUnknownKey], [ErrUnknownHookEvent]), such
// as those of a Claude Code newer than the package. They are written
// unchanged and listed in Bundle.Warnings instead of failing Render.
// Every other problem still fails it, including an Extra value that is
// not valid JSON. By default unknown keys and events fail Render.
func AllowUnknown() RenderOption {
	return func(o *renderOptions) { o.allowUnknown = true }
}

// WithInlineFlags passes the session settings, the MCP configuration and
// the system prompt as JSON or text on the command line (--settings
// <json>, --mcp-config <json>, --system-prompt / --append-system-prompt)
// instead of as files under launch/. Command lines are visible to other
// users of the target: keep secrets out of these values. By default
// they are files.
func WithInlineFlags() RenderOption {
	return func(o *renderOptions) { o.inline = true }
}

// Render validates p and returns its files and launch parameters. It
// does no I/O.
//
// Config-directory files, relative to Layout.ConfigDir: settings.json,
// .claude.json, CLAUDE.md, rules/, agents/, commands/, skills/<name>/,
// output-styles/, the User.Files, and launch/settings.json,
// launch/mcp.json and launch/system-prompt.md. Project files, relative to
// Layout.WorkDir: CLAUDE.md, .mcp.json and .claude/... With a WorkDir,
// Bundle.Project is a project tree even when p has no Project, so that
// applying it cleans up after an earlier profile.
//
// Launch.Args holds, in order: --settings, --setting-sources,
// --mcp-config, --strict-mcp-config, the system prompt flag, --add-dir
// and --plugin-dir. Launch.Env sets CLAUDE_CONFIG_DIR plus p.Env;
// Launch.SecretEnv holds p.SecretEnv and p.Auth. Both maps are never
// nil, so variables can be added after Render. Launch.Unset drops the
// markers of an
// enclosing Claude Code session and, when p.Auth is set, inherited
// credential and provider variables.
//
// It returns an error wrapping [ErrLayout] for a bad Layout, or the
// validation problems joined (see [Problems]), with paths prefixed by
// the part of the profile: "user.settings.hooks...", "project.agents[0]
// ...", "session...", "mcp...", "state...", "auth", "env...". Any
// problem fails Render, unless [AllowUnknown] lets it accept unknown
// keys and hook events.
func (p *Profile) Render(l Layout, opts ...RenderOption) (*Bundle, error) {
	var o renderOptions
	for _, opt := range opts {
		opt(&o)
	}
	if !validAbsPath(l.ConfigDir) {
		return nil, fmt.Errorf("%w: ConfigDir %q is not a clean absolute path", ErrLayout, l.ConfigDir)
	}
	if l.WorkDir != "" && !validAbsPath(l.WorkDir) {
		return nil, fmt.Errorf("%w: WorkDir %q is not a clean absolute path", ErrLayout, l.WorkDir)
	}
	if p.Project != nil && l.WorkDir == "" {
		return nil, fmt.Errorf("%w: the profile has a Project but Layout has no WorkDir", ErrLayout)
	}

	var ps problems
	p.validate(&ps)
	var warnings []*ValidationError
	if o.allowUnknown {
		warnings = ps.extract(func(err error) bool {
			return errors.Is(err, ErrUnknownKey) || errors.Is(err, ErrUnknownHookEvent)
		})
	}
	if err := ps.err(); err != nil {
		return nil, err
	}

	cfg := fileSet{ps: &ps, at: "user"}
	cfg.scope(&p.User, "")
	state := p.State
	if p.setsCodeMode() {
		// Claude Code asks about Code Mode whenever the variable is
		// set, whatever its value, so accept the caveats unless the
		// profile already answered.
		if state.CodeModeCaveatsAccepted == nil {
			state.CodeModeCaveatsAccepted = new(true)
		}
		if state.CodeModeAutoModeCaveatAccepted == nil {
			state.CodeModeAutoModeCaveatAccepted = new(true)
		}
	}
	if !state.empty() {
		cfg.json(".claude.json", state, ApplyMergeObject)
	}
	launch := Launch{Env: map[string]string{}}
	var args []string
	if p.Session != nil {
		if o.inline {
			args = append(args, "--settings", cfg.inline(p.Session))
		} else {
			cfg.json("launch/settings.json", p.Session, ApplyReplace)
			args = append(args, "--settings", path.Join(l.ConfigDir, "launch/settings.json"))
		}
	}
	switch {
	case p.NoFileSettings:
		args = append(args, "--setting-sources", "")
	case p.SettingSources != nil:
		names := make([]string, len(p.SettingSources))
		for i, s := range p.SettingSources {
			names[i] = string(s)
		}
		args = append(args, "--setting-sources", strings.Join(names, ","))
	}
	if !p.MCP.empty() {
		if o.inline {
			args = append(args, "--mcp-config", cfg.inline(p.MCP))
		} else {
			cfg.json("launch/mcp.json", p.MCP, ApplyReplace)
			args = append(args, "--mcp-config", path.Join(l.ConfigDir, "launch/mcp.json"))
		}
	}
	if p.StrictMCP {
		args = append(args, "--strict-mcp-config")
	}
	if p.SystemPrompt != "" {
		flag := "--append-system-prompt"
		if p.ReplaceSystemPrompt {
			flag = "--system-prompt"
		}
		if o.inline {
			args = append(args, flag, p.SystemPrompt)
		} else {
			cfg.add("launch/system-prompt.md", File{Data: []byte(p.SystemPrompt)})
			args = append(args, flag+"-file", path.Join(l.ConfigDir, "launch/system-prompt.md"))
		}
	}
	for _, d := range p.AddDirs {
		args = append(args, "--add-dir", d)
	}
	for _, d := range p.PluginDirs {
		args = append(args, "--plugin-dir", d)
	}
	launch.Args = args

	var project *fileSet
	if l.WorkDir != "" {
		project = &fileSet{ps: &ps, at: "project"}
	}
	if p.Project != nil {
		project.scope(&p.Project.Scope, ".claude/")
		if p.Project.LocalSettings != nil {
			project.json(".claude/settings.local.json", p.Project.LocalSettings, ApplyOwnKeys)
		}
		if p.Project.MCP != nil {
			project.json(".mcp.json", p.Project.MCP, ApplyReplace)
		}
	}
	if err := ps.err(); err != nil {
		return nil, err
	}

	b := &Bundle{Warnings: warnings}
	var err error
	if b.Config, err = newTree(cfg.files, defaultManifest); err != nil {
		return nil, err
	}
	if project != nil {
		if b.Project, err = newTree(project.files, projectManifest); err != nil {
			return nil, err
		}
	}

	maps.Copy(launch.Env, p.Env)
	launch.Env["CLAUDE_CONFIG_DIR"] = l.ConfigDir
	launch.SecretEnv = map[string]string{}
	maps.Copy(launch.SecretEnv, p.SecretEnv)
	maps.Copy(launch.SecretEnv, p.Auth.env())
	launch.Unset = sessionMarkers()
	if !p.Auth.empty() {
		launch.Unset = append(launch.Unset, credentialVars()...)
	}
	slices.Sort(launch.Unset)
	b.Launch = launch
	return b, nil
}

// setsCodeMode reports whether the profile sets [CodeModeEnv] in its
// own environment or in the env of its user or session settings.
func (p *Profile) setsCodeMode() bool {
	if _, ok := p.Env[CodeModeEnv]; ok {
		return true
	}
	if p.User.Settings != nil {
		if _, ok := p.User.Settings.Env[CodeModeEnv]; ok {
			return true
		}
	}
	if p.Session != nil {
		if _, ok := p.Session.Env[CodeModeEnv]; ok {
			return true
		}
	}
	return false
}

// sessionMarkers are variables an enclosing Claude Code session sets
// that change how a nested one behaves (CLAUDE_CODE_CHILD_SESSION turns
// transcripts off, for example).
func sessionMarkers() []string {
	return []string{
		"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SSE_PORT", "CLAUDE_CODE_CHILD_SESSION",
		"CLAUDE_PID", "CLAUDE_EFFORT", "CLAUDE_CODE_SIMPLE", "CLAUDE_CODE_SAFE_MODE",
	}
}

// credentialVars are inherited variables that would override or
// redirect an Auth: other credentials and third-party providers.
func credentialVars() []string {
	return []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_OAUTH_TOKEN",
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
	}
}

// validate reports problems with p.
func (p *Profile) validate(ps *problems) {
	p.User.validate(ps, "user")
	if p.Project != nil {
		p.Project.validate(ps, "project")
		p.Project.Settings.checkScope(ps, "project.settings", SourceProject)
		if p.Project.LocalSettings != nil {
			p.Project.LocalSettings.validate(ps, "project.localSettings")
			p.Project.LocalSettings.checkScope(ps, "project.localSettings", SourceLocal)
		}
		p.Project.MCP.validate(ps, "project.mcp")
	}
	p.Session.validate(ps, "session")
	p.MCP.validate(ps, "mcp")
	seen := map[SettingSource]bool{}
	for i, s := range p.SettingSources {
		switch {
		case s != SourceUser && s != SourceProject && s != SourceLocal:
			ps.addf(index("settingSources", i), ErrInvalid, "unknown setting source %q", s)
		case seen[s]:
			ps.addf(index("settingSources", i), ErrConflict, "duplicate setting source %q", s)
		}
		seen[s] = true
	}
	if p.NoFileSettings && p.SettingSources != nil {
		ps.addf("settingSources", ErrConflict, "NoFileSettings and SettingSources both set")
	}
	if p.ReplaceSystemPrompt && p.SystemPrompt == "" {
		ps.addf("systemPrompt", ErrInvalid, "ReplaceSystemPrompt without a SystemPrompt")
	}
	for i, d := range p.AddDirs {
		if !validAbsPath(d) {
			ps.addf(index("addDirs", i), ErrPath, "%q is not a clean absolute path", d)
		}
	}
	for i, d := range p.PluginDirs {
		if !validAbsPath(d) {
			ps.addf(index("pluginDirs", i), ErrPath, "%q is not a clean absolute path", d)
		}
	}
	p.State.validate(ps, "state")
	p.Auth.validate(ps, "auth")
	if p.Auth.GatewayOnly {
		p.validateGateway(ps)
	}
	checkEnv(ps, "env", p.Env)
	checkReserved(ps, "env", p.Env)
	checkEnv(ps, "secretEnv", p.SecretEnv)
	checkReserved(ps, "secretEnv", p.SecretEnv)
	for _, k := range sortedKeys(p.SecretEnv) {
		if _, dup := p.Env[k]; dup {
			ps.addf(field("secretEnv", k), ErrConflict, "also set in Env")
		}
	}
}

// checkReserved reports the environment names Render sets itself: the
// credential variables, which belong in Auth, and CLAUDE_CONFIG_DIR.
func checkReserved(ps *problems, at string, env map[string]string) {
	for _, k := range sortedKeys(env) {
		if k == "CLAUDE_CONFIG_DIR" {
			ps.addf(field(at, k), ErrConflict, "set by Render from Layout.ConfigDir")
		}
		if isCredentialVar(k) {
			ps.addf(field(at, k), ErrConflict, "credentials belong in Auth, which keeps them out of persisted environment")
		}
	}
}

// isCredentialVar reports whether k is one of the variables Auth sets.
func isCredentialVar(k string) bool {
	return slices.Contains(credentialVars()[:4], k)
}

// validate reports problems with s at path at.
func (s *Scope) validate(ps *problems, at string) {
	s.Settings.validate(ps, field(at, "settings"))
	names := func(kind string, n int, name func(int) string) {
		seen := map[string]bool{}
		for i := range n {
			if seen[name(i)] {
				ps.addf(field(index(field(at, kind), i), "name"), ErrConflict, "duplicate name %q", name(i))
			}
			seen[name(i)] = true
		}
	}
	for i := range s.Rules {
		s.Rules[i].validate(ps, index(field(at, "rules"), i))
	}
	names("rules", len(s.Rules), func(i int) string { return s.Rules[i].Name })
	for i := range s.Agents {
		s.Agents[i].validate(ps, index(field(at, "agents"), i))
	}
	names("agents", len(s.Agents), func(i int) string { return s.Agents[i].Name })
	for i := range s.Commands {
		s.Commands[i].validate(ps, index(field(at, "commands"), i))
	}
	names("commands", len(s.Commands), func(i int) string { return s.Commands[i].Name })
	for i := range s.Skills {
		s.Skills[i].validate(ps, index(field(at, "skills"), i))
	}
	names("skills", len(s.Skills), func(i int) string { return s.Skills[i].Name })
	for i := range s.OutputStyles {
		s.OutputStyles[i].validate(ps, index(field(at, "outputStyles"), i))
	}
	names("outputStyles", len(s.OutputStyles), func(i int) string { return s.OutputStyles[i].Name })
	for _, p := range sortedKeys(s.Files) {
		if !validRelPath(p) {
			ps.addf(field(field(at, "files"), p), ErrPath, "%q is not a clean relative path", p)
		}
	}
}

// fileSet collects the files of one tree and reports collisions.
type fileSet struct {
	ps    *problems
	at    string
	files map[string]File
}

// add adds f at name, reporting a collision at the set's path.
func (set *fileSet) add(name string, f File) {
	if set.files == nil {
		set.files = map[string]File{}
	}
	if _, dup := set.files[name]; dup {
		set.ps.addf(field(field(set.at, "files"), name), ErrConflict, "%q is generated twice", name)
		return
	}
	set.files[name] = f
}

// json adds v, indented, at name with apply mode m.
func (set *fileSet) json(name string, v any, m ApplyMode) {
	data, err := jsonobj.Indent(v)
	if err != nil {
		set.ps.addf(field(field(set.at, "files"), name), ErrInvalid, "encode: %v", err)
		return
	}
	set.add(name, File{Data: data, Apply: m})
}

// inline returns v as compact JSON for a command-line flag.
func (set *fileSet) inline(v any) string {
	data, err := jsonobj.Encode(v)
	if err != nil {
		set.ps.addf("", ErrInvalid, "encode: %v", err)
	}
	return string(data)
}

// markdown adds the rendered file at name.
func (set *fileSet) markdown(name string, render func() ([]byte, error)) {
	data, err := render()
	if err != nil {
		set.ps.addf(field(field(set.at, "files"), name), ErrInvalid, "render: %v", err)
		return
	}
	set.add(name, File{Data: data})
}

// scope adds the files of s, with dir ("" or ".claude/") before the
// scope's directories. ClaudeMD always goes to the tree's root.
func (set *fileSet) scope(s *Scope, dir string) {
	if s.Settings != nil {
		set.json(dir+"settings.json", s.Settings, ApplyOwnKeys)
	}
	if s.ClaudeMD != "" {
		set.add("CLAUDE.md", File{Data: []byte(s.ClaudeMD)})
	}
	for i := range s.Rules {
		set.markdown(dir+"rules/"+s.Rules[i].Name+".md", s.Rules[i].render)
	}
	for i := range s.Agents {
		set.markdown(dir+"agents/"+s.Agents[i].Name+".md", s.Agents[i].render)
	}
	for i := range s.Commands {
		set.markdown(dir+"commands/"+s.Commands[i].Name+".md", s.Commands[i].render)
	}
	for i := range s.Skills {
		sk := &s.Skills[i]
		set.markdown(dir+"skills/"+sk.Name+"/SKILL.md", sk.render)
		for _, p := range sortedKeys(sk.Files) {
			set.add(dir+"skills/"+sk.Name+"/"+p, sk.Files[p])
		}
	}
	for i := range s.OutputStyles {
		set.markdown(dir+"output-styles/"+s.OutputStyles[i].Name+".md", s.OutputStyles[i].render)
	}
	for _, p := range sortedKeys(s.Files) {
		set.add(dir+p, s.Files[p])
	}
}
