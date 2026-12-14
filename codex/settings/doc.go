// Package settings builds a Codex CLI launch: the command line, the
// environment and the CODEX_HOME files, and finds the session Codex
// started.
//
// [Render] turns a [Profile] (model, model providers, MCP servers,
// skills, credentials) and a [Layout] (CODEX_HOME, binary) into a
// [Bundle]. It does no I/O. [Bundle.Launch] returns the [Launch]: Argv
// with the configuration as "-c key=value" TOML overrides, the
// environment, and the files to write. [Apply] writes those files into
// CODEX_HOME, atomically and with exact modes (auth.json is 0600), and
// removes what an earlier Apply wrote that is no longer wanted.
// [FindSession] discovers the session ID under CODEX_HOME/sessions after
// Codex has started, for "codex resume".
//
// Every launch turns Codex's shell snapshot off, because the snapshot
// copies the run's environment, secrets included, to disk.
//
// Secrets never reach the command line: an API key goes to auth.json,
// provider and MCP tokens travel as environment variables named in
// [Profile.SecretEnv]. Values in Profile.Extra, MCP Env and provider
// headers are on the command line, so they must not be secret.
//
// The zero Profile is valid. [Profile], [Bundle] and [Launch] are plain
// data and safe for concurrent reads; [Apply] must not run concurrently
// on the same directory. Only the standard library is used.
//
// Options and key names were checked against Codex CLI's published
// configuration reference; Codex itself is never run.
package settings
