package settings

import (
	"maps"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/hostexec"
)

// Launch is how to start Claude Code with a rendered profile: plain data
// that os/exec, hostexec, claude/headless or a terminal runtime consume.
//
// Env is safe to persist and log; SecretEnv holds credentials and must
// never be persisted, logged or put on a command line. String redacts it.
type Launch struct {
	// Args are the configuration flags, in a fixed order. Append run
	// flags (-p, --output-format, --resume, ...) after them, and put the
	// prompt last after "--": --add-dir and --mcp-config take several
	// values and would otherwise swallow a bare prompt.
	Args []string
	// Env holds non-secret variables such as CLAUDE_CONFIG_DIR.
	// Profile.Render never leaves it nil.
	Env map[string]string
	// SecretEnv holds the credential from [Auth] and the variables of
	// Profile.SecretEnv. Profile.Render never leaves it nil, so more
	// secrets can be added after Render.
	SecretEnv map[string]string
	// Unset names inherited variables to remove before Env and SecretEnv
	// apply: markers of an enclosing Claude Code session, and with an
	// Auth set, provider and credential variables that would override it.
	Unset []string
}

// Environ returns base without the Unset names and without names that
// Env or SecretEnv set, followed by Env and SecretEnv as sorted
// "NAME=value" entries (SecretEnv wins over Env). base is not modified;
// pass os.Environ() to start a local process.
func (l Launch) Environ(base []string) []string {
	merged := l.envEntries()
	out := make([]string, 0, len(base)+len(merged))
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(l.Unset, name) {
			continue
		}
		if _, set := l.Env[name]; set {
			continue
		}
		if _, set := l.SecretEnv[name]; set {
			continue
		}
		out = append(out, kv)
	}
	return append(out, merged...)
}

// Command returns a [hostexec.Cmd] that runs name (usually "claude") on h
// with Args followed by args. Env and SecretEnv go to Cmd.Env, which
// hostexec never puts on a command line, and Unset to Cmd.Unset. A nil
// h means this machine. Set Dir, Stdin and the outputs before starting
// it.
func (l Launch) Command(h *hostexec.Host, name string, args ...string) *hostexec.Cmd {
	cmd := hostOrLocal(h).Command(name, append(slices.Clone(l.Args), args...)...)
	cmd.Env = l.envEntries()
	cmd.Unset = slices.Clone(l.Unset)
	return cmd
}

// String describes l with SecretEnv values redacted.
func (l Launch) String() string {
	var b strings.Builder
	b.WriteString("settings.Launch{Args:")
	b.WriteString(quoteList(l.Args))
	b.WriteString(" Env:[")
	for i, k := range sortedKeys(l.Env) {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(k + "=" + l.Env[k])
	}
	b.WriteString("] SecretEnv:[")
	for i, k := range sortedKeys(l.SecretEnv) {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(k + "=<redacted>")
	}
	b.WriteString("] Unset:")
	b.WriteString(quoteList(l.Unset))
	b.WriteString("}")
	return b.String()
}

// GoString is like String, so %#v redacts too.
func (l Launch) GoString() string { return l.String() }

// envEntries returns Env then SecretEnv as sorted NAME=value entries;
// a SecretEnv name replaces the same Env name.
func (l Launch) envEntries() []string {
	names := map[string]string{}
	maps.Copy(names, l.Env)
	maps.Copy(names, l.SecretEnv)
	out := make([]string, 0, len(names))
	for _, k := range sortedKeys(names) {
		out = append(out, k+"="+names[k])
	}
	return out
}

// quoteList renders args quoted for a POSIX shell, in brackets.
func quoteList(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = ShellQuote(a)
	}
	return "[" + strings.Join(q, " ") + "]"
}

// ShellQuote quotes s for a POSIX shell, for hook and status line
// command strings: s is returned unchanged if it is not empty and holds
// only letters, digits and "@%+=:,./-_"; otherwise it is wrapped in
// single quotes, with each ' written as '\”.
func ShellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !isAlnum(r) && !strings.ContainsRune("@%+=:,./-_", r)
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
