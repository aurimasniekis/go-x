package settings

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/codex/settings/internal/toml"
)

// Layout says where a launch lives.
type Layout struct {
	// Home is the CODEX_HOME directory: an absolute, clean path.
	// Required.
	Home string
	// Binary is the Codex executable, the first element of Launch.Argv.
	// Empty means "codex".
	Binary string
}

// File is one file of a CODEX_HOME tree.
type File struct {
	// Path is a slash path relative to CODEX_HOME.
	Path string
	// Data is the content. It can be a credential: do not log it.
	Data []byte
	// Mode is the permission, 0600 for credentials.
	Mode uint32
}

// Bundle is a rendered [Profile]: what to run and what to write first. It
// is plain data, safe to read from several goroutines.
type Bundle struct {
	home      string
	argv      []string
	env       map[string]string
	secretEnv map[string]string
	files     []File
	// remove lists files an Apply removes even though it did not write
	// them; removeDirs lists directories it removes whole.
	remove     []string
	removeDirs []string
}

// Launch is how to start Codex: plain data for os/exec, hostexec or a
// terminal runtime.
//
// Env is safe to persist and log. SecretEnv holds credentials and Files
// may hold some (auth.json): never persist or log them. String redacts
// both. Argv holds no secret.
type Launch struct {
	// Argv starts with the binary, then the configuration flags in a
	// fixed order. Append subcommands and run flags after them ("resume
	// <id>", "exec", the prompt after "--").
	Argv []string
	// Env holds non-secret variables: CODEX_HOME.
	Env map[string]string
	// SecretEnv holds [Profile.SecretEnv]. Never nil.
	SecretEnv map[string]string
	// Files are the files [Apply] writes into CODEX_HOME, sorted by path.
	Files []File
}

// Launch returns the launch of b. The result shares nothing with b.
func (b Bundle) Launch() Launch {
	files := slices.Clone(b.files)
	for i := range files {
		files[i].Data = slices.Clone(files[i].Data)
	}
	return Launch{
		Argv:      slices.Clone(b.argv),
		Env:       maps.Clone(b.env),
		SecretEnv: maps.Clone(b.secretEnv),
		Files:     files,
	}
}

// Home returns CODEX_HOME.
func (b Bundle) Home() string { return b.home }

// String describes l with secrets redacted: Argv, Env, the names of
// SecretEnv and the paths and modes of Files.
func (l Launch) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "settings.Launch{Argv:%q Env:%v SecretEnv:[", l.Argv, l.Env)
	for i, k := range slices.Sorted(maps.Keys(l.SecretEnv)) {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(k + "=<redacted>")
	}
	b.WriteString("] Files:[")
	for i, f := range l.Files {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%s(%04o)", f.Path, f.Mode)
	}
	b.WriteString("]}")
	return b.String()
}

// GoString is like String, so %#v redacts too.
func (l Launch) GoString() string { return l.String() }

// Render turns p into a [Bundle] for layout. It does no I/O. Errors wrap
// [ErrInvalid].
//
// Every launch gets "-c features.shell_snapshot=false": Codex's shell
// snapshot copies the run's environment, secrets included, into
// CODEX_HOME/shell_snapshots. [Apply] also removes that directory.
//
// The flags come in a fixed order: Extra (sorted by key), providers, MCP
// servers, model_provider, the shell snapshot override, -m, -s, -a,
// --add-dir. The snapshot override comes after Extra so that an Extra
// "features.shell_snapshot" (or a "features" table) cannot re-enable it.
func Render(p Profile, layout Layout) (Bundle, error) {
	home := layout.Home
	if !validAbs(home) {
		return Bundle{}, invalid("Layout.Home %q is not a clean absolute path", home)
	}
	bin := layout.Binary
	if bin == "" {
		bin = "codex"
	}
	var ov overrides
	for _, k := range slices.Sorted(maps.Keys(p.Extra)) {
		if k == "" || strings.HasPrefix(k, ".") || strings.HasSuffix(k, ".") || strings.Contains(k, "..") {
			ov.fail(invalid("Extra key %q is not a dotted key", k))
			continue
		}
		ov.addKey(k, p.Extra[k], strings.Split(k, ".")...)
	}
	renderProviders(&ov, p.Providers)
	renderMCP(&ov, p.MCPServers)
	if p.Provider != "" {
		ov.add("model_provider", p.Provider)
	}
	// Last, so no Extra value can switch the snapshot back on.
	ov.add("features.shell_snapshot", false)
	if ov.err != nil {
		return Bundle{}, ov.err
	}
	argv := []string{bin}
	argv = append(argv, ov.args...)
	if p.Model != "" {
		argv = append(argv, "-m", p.Model)
	}
	if p.Sandbox != "" {
		if !slices.Contains([]string{"read-only", "workspace-write", "danger-full-access"}, p.Sandbox) {
			return Bundle{}, invalid("Sandbox %q", p.Sandbox)
		}
		argv = append(argv, "-s", p.Sandbox)
	}
	if p.Approval != "" {
		if !slices.Contains([]string{"untrusted", "on-failure", "on-request", "never"}, p.Approval) {
			return Bundle{}, invalid("Approval %q", p.Approval)
		}
		argv = append(argv, "-a", p.Approval)
	}
	for _, d := range p.AddDirs {
		if d == "" {
			return Bundle{}, invalid("AddDirs holds an empty path")
		}
		argv = append(argv, "--add-dir", d)
	}
	b := Bundle{
		home:       home,
		argv:       argv,
		env:        map[string]string{"CODEX_HOME": home},
		secretEnv:  maps.Clone(p.SecretEnv),
		removeDirs: []string{"shell_snapshots"},
	}
	if b.secretEnv == nil {
		b.secretEnv = map[string]string{}
	}
	for k := range b.secretEnv {
		if k == "" || strings.ContainsAny(k, "=\x00") {
			return Bundle{}, invalid("SecretEnv name %q", k)
		}
	}
	files, err := renderSkills(p.Skills)
	if err != nil {
		return Bundle{}, err
	}
	switch {
	case p.Auth.APIKey != "" && p.Auth.Clear:
		return Bundle{}, invalid("Auth.APIKey and Auth.Clear are exclusive")
	case p.Auth.APIKey != "":
		data, err := json.Marshal(map[string]string{"auth_mode": "apikey", "OPENAI_API_KEY": p.Auth.APIKey})
		if err != nil {
			return Bundle{}, fmt.Errorf("%w: auth: %w", ErrInvalid, err)
		}
		files = append(files, File{Path: "auth.json", Data: data, Mode: 0o600})
	case p.Auth.Clear:
		b.remove = []string{"auth.json", "auth.lock"}
	}
	slices.SortFunc(files, func(a, c File) int { return strings.Compare(a.Path, c.Path) })
	b.files = files
	return b, nil
}

// overrides collects "-c key=value" pairs and the first error.
type overrides struct {
	args []string
	err  error
}

func (o *overrides) fail(err error) {
	if o.err == nil {
		o.err = err
	}
}

// add appends -c <dotted key>=<value> for the key segments.
func (o *overrides) add(key string, v any, segs ...string) {
	if len(segs) == 0 {
		segs = strings.Split(key, ".")
	}
	o.addKey(key, v, segs...)
}

func (o *overrides) addKey(label string, v any, segs ...string) {
	k, err := toml.DottedKey(segs...)
	if err == nil {
		var val string
		if val, err = toml.Value(v); err == nil {
			o.args = append(o.args, "-c", k+"="+val)
			return
		}
	}
	o.fail(invalid("%s: %v", label, err))
}

func renderProviders(o *overrides, providers map[string]ModelProvider) {
	for _, id := range slices.Sorted(maps.Keys(providers)) {
		mp := providers[id]
		if !nameRE.MatchString(id) {
			o.fail(invalid("provider ID %q: want letters, digits, _ and -", id))
			continue
		}
		if mp.Name == "" || mp.BaseURL == "" {
			o.fail(invalid("provider %q needs Name and BaseURL", id))
			continue
		}
		pre := []string{"model_providers", id}
		field := func(name string, v any) { o.addKey("provider "+id, v, append(slices.Clone(pre), name)...) }
		field("name", mp.Name)
		field("base_url", mp.BaseURL)
		if mp.EnvKey != "" {
			field("env_key", mp.EnvKey)
		}
		if mp.WireAPI != "" {
			field("wire_api", mp.WireAPI)
		}
		if len(mp.QueryParams) > 0 {
			field("query_params", mp.QueryParams)
		}
		if len(mp.Headers) > 0 {
			field("http_headers", mp.Headers)
		}
		if len(mp.EnvHeaders) > 0 {
			field("env_http_headers", mp.EnvHeaders)
		}
	}
}

func renderMCP(o *overrides, servers map[string]MCPServer) {
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		s := servers[name]
		if !nameRE.MatchString(name) {
			o.fail(invalid("MCP server name %q: want letters, digits, _ and -", name))
			continue
		}
		if (s.Command == "") == (s.URL == "") {
			o.fail(invalid("MCP server %q needs exactly one of Command and URL", name))
			continue
		}
		if s.URL != "" && (len(s.Args) > 0 || len(s.Env) > 0 || len(s.EnvVars) > 0) {
			o.fail(invalid("MCP server %q: Args, Env and EnvVars belong to Command servers", name))
			continue
		}
		if s.Command != "" && s.BearerTokenEnv != "" {
			o.fail(invalid("MCP server %q: BearerTokenEnv belongs to URL servers", name))
			continue
		}
		field := func(key string, v any) { o.addKey("MCP server "+name, v, "mcp_servers", name, key) }
		if s.Command != "" {
			field("command", s.Command)
			if len(s.Args) > 0 {
				field("args", s.Args)
			}
			if len(s.Env) > 0 {
				field("env", s.Env)
			}
			if len(s.EnvVars) > 0 {
				field("env_vars", s.EnvVars)
			}
		} else {
			field("url", s.URL)
			if s.BearerTokenEnv != "" {
				field("bearer_token_env_var", s.BearerTokenEnv)
			}
		}
		if s.StartupTimeoutSec < 0 || s.ToolTimeoutSec < 0 {
			o.fail(invalid("MCP server %q: negative timeout", name))
			continue
		}
		if s.StartupTimeoutSec > 0 {
			field("startup_timeout_sec", s.StartupTimeoutSec)
		}
		if s.ToolTimeoutSec > 0 {
			field("tool_timeout_sec", s.ToolTimeoutSec)
		}
		if s.Disabled {
			field("enabled", false)
		}
	}
}

func renderSkills(skills []Skill) ([]File, error) {
	var files []File
	seen := map[string]bool{}
	for _, s := range skills {
		if !skillNameRE.MatchString(s.Name) || s.Name == ".." {
			return nil, invalid("skill name %q", s.Name)
		}
		if seen[s.Name] {
			return nil, invalid("duplicate skill %q", s.Name)
		}
		seen[s.Name] = true
		if s.Description == "" {
			return nil, invalid("skill %q needs a Description", s.Name)
		}
		name, _ := json.Marshal(s.Name)
		desc, err := json.Marshal(s.Description) // a JSON string is a valid YAML scalar
		if err != nil {
			return nil, invalid("skill %q: %v", s.Name, err)
		}
		doc := "---\nname: " + string(name) + "\ndescription: " + string(desc) + "\n---\n\n" + strings.TrimLeft(s.Body, "\n")
		if !strings.HasSuffix(doc, "\n") {
			doc += "\n"
		}
		dir := path.Join("skills", s.Name)
		files = append(files, File{Path: path.Join(dir, "SKILL.md"), Data: []byte(doc), Mode: 0o644})
		for rel, data := range s.Files {
			if !validRel(rel) || rel == "SKILL.md" {
				return nil, invalid("skill %q: file path %q", s.Name, rel)
			}
			mode := uint32(0o644)
			if slices.Contains(s.Executable, rel) {
				mode = 0o755
			}
			files = append(files, File{Path: path.Join(dir, rel), Data: slices.Clone(data), Mode: mode})
		}
		for _, rel := range s.Executable {
			if _, ok := s.Files[rel]; !ok {
				return nil, invalid("skill %q: Executable names %q, which is not in Files", s.Name, rel)
			}
		}
	}
	return files, nil
}

// validAbs reports whether p is a clean absolute slash path.
func validAbs(p string) bool {
	return strings.HasPrefix(p, "/") && path.Clean(p) == p && !strings.ContainsRune(p, 0)
}

// validRel reports whether p is a clean relative slash path without "." or "..".
func validRel(p string) bool {
	return p != "." && !strings.ContainsRune(p, 0) && !strings.Contains(p, "\\") && validFSPath(p)
}
