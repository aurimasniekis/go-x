package settings

import (
	"maps"
	"slices"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// MergeSettings layers overlays over base, in order, and returns the
// result as a new Settings. It follows Claude Code's own rules where it
// has them:
//
//   - Strings and pointers: a set (non-empty, non-nil) overlay value wins.
//   - FallbackModel and StatusLine: a set overlay value replaces the
//     earlier one whole.
//   - Lists (permission rules, additional directories, MCP server lists,
//     autoMode and sandbox lists): concatenated; duplicates are dropped,
//     keeping the first.
//   - Env: merged per key; the overlay wins.
//   - Hooks: per event, groups with the same matcher get the overlay's
//     hooks appended (skipping equal hooks); other groups are appended.
//   - Extra, at every level: JSON objects are merged recursively, any
//     other value is replaced.
//
// Merging never removes anything; edit the result to remove. Nil
// arguments are skipped. The inputs are never modified, and the result
// shares no memory with them.
func MergeSettings(base *Settings, overlays ...*Settings) *Settings {
	out := &Settings{}
	for _, s := range append([]*Settings{base}, overlays...) {
		if s != nil {
			mergeSettings(out, s)
		}
	}
	return out
}

// mergeSettings merges src into dst, copying everything it takes.
func mergeSettings(dst, src *Settings) {
	setString(&dst.Model, src.Model)
	setString(&dst.EffortLevel, src.EffortLevel)
	if src.FallbackModel != nil {
		dst.FallbackModel = slices.Clone(src.FallbackModel)
	}
	setString(&dst.OutputStyle, src.OutputStyle)
	dst.Env = mergeMap(dst.Env, src.Env)
	if src.Permissions != nil {
		if dst.Permissions == nil {
			dst.Permissions = &Permissions{}
		}
		mergePermissions(dst.Permissions, src.Permissions)
	}
	dst.Hooks = mergeHooks(dst.Hooks, src.Hooks)
	setPtr(&dst.DisableAllHooks, src.DisableAllHooks)
	if src.StatusLine != nil {
		dst.StatusLine = src.StatusLine.clone()
	}
	if src.SubagentStatusLine != nil {
		dst.SubagentStatusLine = src.SubagentStatusLine.clone()
	}
	setString(&dst.APIKeyHelper, src.APIKeyHelper)
	if src.Sandbox != nil {
		if dst.Sandbox == nil {
			dst.Sandbox = &Sandbox{}
		}
		mergeSandbox(dst.Sandbox, src.Sandbox)
	}
	if src.AutoMode != nil {
		if dst.AutoMode == nil {
			dst.AutoMode = &AutoMode{}
		}
		a, b := dst.AutoMode, src.AutoMode
		a.Environment = appendUnique(a.Environment, b.Environment)
		a.Allow = appendUnique(a.Allow, b.Allow)
		a.SoftDeny = appendUnique(a.SoftDeny, b.SoftDeny)
		a.HardDeny = appendUnique(a.HardDeny, b.HardDeny)
		setPtr(&a.ClassifyAllShell, b.ClassifyAllShell)
		a.Extra = jsonobj.MergeMaps(a.Extra, b.Extra)
	}
	setPtr(&dst.EnableAllProjectMCPServers, src.EnableAllProjectMCPServers)
	dst.EnabledMCPJSONServers = appendUnique(dst.EnabledMCPJSONServers, src.EnabledMCPJSONServers)
	dst.DisabledMCPJSONServers = appendUnique(dst.DisabledMCPJSONServers, src.DisabledMCPJSONServers)
	setPtr(&dst.AutoMemoryEnabled, src.AutoMemoryEnabled)
	setString(&dst.AutoMemoryDirectory, src.AutoMemoryDirectory)
	setPtr(&dst.SkipDangerousModePermissionPrompt, src.SkipDangerousModePermissionPrompt)
	setPtr(&dst.SkipAutoPermissionPrompt, src.SkipAutoPermissionPrompt)
	setString(&dst.TUI, src.TUI)
	setString(&dst.Theme, src.Theme)
	setPtr(&dst.CleanupPeriodDays, src.CleanupPeriodDays)
	dst.Extra = jsonobj.MergeMaps(dst.Extra, src.Extra)
}

// mergePermissions merges src into dst.
func mergePermissions(dst, src *Permissions) {
	dst.Allow = appendUnique(dst.Allow, src.Allow)
	dst.Ask = appendUnique(dst.Ask, src.Ask)
	dst.Deny = appendUnique(dst.Deny, src.Deny)
	dst.AdditionalDirectories = appendUnique(dst.AdditionalDirectories, src.AdditionalDirectories)
	setString(&dst.DefaultMode, src.DefaultMode)
	setString(&dst.DisableBypassPermissionsMode, src.DisableBypassPermissionsMode)
	setPtr(&dst.DenyInsteadOfPrompting, src.DenyInsteadOfPrompting)
	setPtr(&dst.BlockReadsOutsideWorkingDirectories, src.BlockReadsOutsideWorkingDirectories)
	setPtr(&dst.BlockWritesOutsideWorkingDirectories, src.BlockWritesOutsideWorkingDirectories)
	dst.Extra = jsonobj.MergeMaps(dst.Extra, src.Extra)
}

// mergeSandbox merges src into dst.
func mergeSandbox(dst, src *Sandbox) {
	setPtr(&dst.Enabled, src.Enabled)
	setPtr(&dst.FailIfUnavailable, src.FailIfUnavailable)
	setPtr(&dst.AutoAllowBashIfSandboxed, src.AutoAllowBashIfSandboxed)
	setPtr(&dst.AllowUnsandboxedCommands, src.AllowUnsandboxedCommands)
	dst.ExcludedCommands = appendUnique(dst.ExcludedCommands, src.ExcludedCommands)
	if f := src.Filesystem; f != nil {
		if dst.Filesystem == nil {
			dst.Filesystem = &SandboxFilesystem{}
		}
		d := dst.Filesystem
		d.AllowWrite = appendUnique(d.AllowWrite, f.AllowWrite)
		d.DenyWrite = appendUnique(d.DenyWrite, f.DenyWrite)
		d.DenyRead = appendUnique(d.DenyRead, f.DenyRead)
		d.AllowRead = appendUnique(d.AllowRead, f.AllowRead)
		d.Extra = jsonobj.MergeMaps(d.Extra, f.Extra)
	}
	if n := src.Network; n != nil {
		if dst.Network == nil {
			dst.Network = &SandboxNetwork{}
		}
		d := dst.Network
		d.AllowedDomains = appendUnique(d.AllowedDomains, n.AllowedDomains)
		d.DeniedDomains = appendUnique(d.DeniedDomains, n.DeniedDomains)
		d.AllowUnixSockets = appendUnique(d.AllowUnixSockets, n.AllowUnixSockets)
		setPtr(&d.AllowLocalBinding, n.AllowLocalBinding)
		d.Extra = jsonobj.MergeMaps(d.Extra, n.Extra)
	}
	dst.Extra = jsonobj.MergeMaps(dst.Extra, src.Extra)
}

// mergeHooks returns dst with src's groups merged in. dst is owned by
// the caller and may be modified; src is copied.
func mergeHooks(dst, src Hooks) Hooks {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = Hooks{}
	}
	for _, e := range sortedKeys(src) {
		for _, g := range src[e] {
			dst.Add(e, g.Matcher, g.Hooks...)
			groups := dst[e]
			i := slices.IndexFunc(groups, func(x MatcherGroup) bool { return x.Matcher == g.Matcher })
			groups[i].Extra = jsonobj.MergeMaps(groups[i].Extra, g.Extra)
		}
	}
	return dst
}

// appendUnique appends the elements of src missing from dst, and drops
// duplicates within src. The result never aliases src.
func appendUnique[T comparable](dst, src []T) []T {
	for _, v := range src {
		if !slices.Contains(dst, v) {
			dst = append(dst, v)
		}
	}
	return dst
}

// mergeMap returns dst with src's entries set. dst is owned by the
// caller; nil dst is allocated when src has entries.
func mergeMap[V any](dst, src map[string]V) map[string]V {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]V, len(src))
	}
	maps.Copy(dst, src)
	return dst
}

// setString sets *dst to src when src is not empty.
func setString[S ~string](dst *S, src S) {
	if src != "" {
		*dst = src
	}
}

// setPtr sets *dst to a copy of *src when src is not nil.
func setPtr[T any](dst **T, src *T) {
	if src != nil {
		v := *src
		*dst = &v
	}
}
