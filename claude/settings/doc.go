// Package settings generates Claude Code configuration — settings files,
// MCP configuration, memory, system prompts, agents, skills, commands,
// output styles and the global state file — and the flags and
// environment to launch Claude Code with it, then writes it to a
// directory on any hostexec Host.
//
// Verified against Claude Code 2.1.346. Nothing is gated on versions:
// keys that need a newer Claude Code say so in their doc comments.
//
// # Documents
//
// [Settings] is a settings.json document, [MCPConfig] an .mcp.json or
// --mcp-config file, and [State] a patch for .claude.json. Typed fields
// cover the keys this package validates or merges; every other key, at
// every level, round-trips through an Extra map of raw JSON, so parsing
// and writing a document never loses what Claude Code added. Output has
// sorted keys and is byte-for-byte deterministic.
//
// Each document has a Validate method (or validates in Render) that
// reports everything Claude Code would reject or silently skip:
// malformed [PermissionRule] values, unknown hook events, hook handlers
// without their required fields, unknown modes and enum values, invalid
// MCP servers, unsafe paths, and keys Claude Code does not document.
// Validation matters because in -p mode Claude Code silently ignores an
// invalid settings file. Problems come back joined; [Problems] lists them
// as [*ValidationError] values with a path such as
// "hooks.PreToolUse[0].hooks[1].type", and errors.Is matches the
// sentinel ([ErrUnknownKey], [ErrUnknownHookEvent], ...). Render with
// [AllowUnknown] to accept keys and hook events newer than this package.
//
// [MergeSettings] layers settings the way Claude Code layers its scopes:
// set scalars win, lists concatenate without duplicates, env merges per
// key, hooks merge per matcher.
//
// [Agent], [Skill], [Command], [OutputStyle] and [RuleFile] render
// Markdown files with YAML frontmatter. Frontmatter values are written
// as JSON, which YAML reads unchanged; parsing existing Markdown files is
// out of scope.
//
// # Profiles
//
// A [Profile] is everything one launch needs: the user [Scope] (the
// config directory), an optional [ProjectScope], session settings for
// --settings, MCP servers for --mcp-config, a system prompt, extra
// directories, [State], an [Auth] credential and environment.
// [Profile.Render] validates it and returns a [Bundle]: a [Tree] of files
// for the config directory (and, with a work directory, one for the
// project, empty when the profile has none), plus a [Launch]
// with Args, Env, SecretEnv and Unset. Render does no I/O and works on
// slash paths, so one system can render for another.
//
// [Unattended] returns a profile for sessions nobody watches (prompts
// denied instead of waiting, the classic renderer, no updates, dialogs
// pre-answered through [UnattendedState]); [MergeProfiles] layers your
// own profile over it. [ProtectRules] returns deny rules that stop the
// file tools from editing the next launch's configuration, and
// [CommandKeys] with [StripKeys] removes command-running keys that a
// session planted in settings.json.
//
// Credentials ([Auth]) and other secrets (Profile.SecretEnv) go only to
// [Launch.SecretEnv]: never into a file or onto a command line. [Auth],
// [Secrets] and [Launch] redact them when printed or logged. With
// Auth.GatewayOnly the launch talks to one gateway only: Render refuses a
// profile with another credential, credential helper or endpoint
// ([ErrGateway]).
//
// # Writing files
//
// [Apply] writes a Tree into a directory on a hostexec Host: this machine
// (a nil Host), an SSH server or a container. [ApplyReplace] files are
// written whole, [ApplyMergeObject] files (.claude.json) are deep-merged
// into what Claude Code wrote, and [ApplyOwnKeys] files (settings.json)
// set only their own top-level keys. A manifest in the directory records
// what Apply owns, so files and keys a later profile drops are removed
// while everything else is kept; it is updated so that an interrupted
// Apply never loses track of what it wrote. Paths that resolve outside
// the directory through symbolic links are refused.
//
// [MergeFile] deep-merges a patch into any other JSON file Claude Code
// writes, without the manifest. Keys an earlier Apply set are removed by
// the next one through [ApplyOwnKeys]; merges only add.
//
// Use [Launch.Command] to start Claude Code on a hostexec Host with the
// launch's environment kept off the command line, or [Launch.Environ]
// with os/exec.
//
// # Experimental
//
// Fields and values marked "Experimental:" rely on undocumented Claude
// Code behavior observed in the version named; they may change or go
// away in any release.
//
// # Zero values and concurrency
//
// The zero value of every document type is an empty document, the zero
// Profile renders an empty configuration, and the zero Tree is empty.
// Documents and profiles are plain data and not safe for concurrent
// mutation; merge functions never modify their inputs. A Tree is
// immutable and safe for concurrent use. Apply must not run
// concurrently on the same directory.
package settings
