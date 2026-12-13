// Package config loads typed configuration from defaults, a strict YAML
// file, environment variables and command-line flags, and reports where each
// value came from.
//
// # Loading
//
// [Load] fills a struct type T. Its keys come from yaml tags (nested structs
// are groups: "http.addr"), its defaults from default tags written in
// environment syntax, its documentation from desc tags. The layers, each
// overriding the one before, are: defaults, the YAML file
// ([Options.Path]), environment variables under [Options.Prefix] (the
// process environment over an optional .env file, [Options.Dotenv]) and
// [Options.Flags]. [Loaded.Sources] maps every key to its [Source].
//
// [Options.Defaults] supplies defaults built in code (default tags fill what
// it leaves zero). [Options.StrictEnv] turns unknown prefixed variables into
// errors, with [Options.AllowEnv] and [Options.ExcludeEnvPrefixes] as the
// exceptions. List values are comma-separated, trimmed, empty items dropped.
//
// The YAML file is decoded strictly: unknown keys, duplicate keys, values of
// the wrong type, a second document and files above [DefaultMaxFileSize]
// are errors. Every problem from every layer is collected into one
// [*Error]; each [Problem] names its source and key and wraps a sentinel
// such as [ErrUnknownKey] or [ErrInvalidValue]. A Validate method on *T runs
// last.
//
// # Secrets
//
// A [Secret] field never prints its value. It may be set from NAME, from
// NAME_FILE (the file's content), or from a reference: "file:<path>" or
// "env:<NAME>". In the YAML file only references are accepted, so a secret
// is never written there; flags cannot set secrets at all.
//
// # Types
//
// Besides strings, booleans, numbers, lists, maps, pointers and any
// [encoding.TextUnmarshaler], the package has [Duration] (time.Duration
// syntax plus whole days, "7d") and [ByteSize] ("64KB", "1.5MiB").
// time.Duration fields read the same syntax. Lists of structs and other
// types without a text form are set in the YAML file only.
//
// # Documentation and flags
//
// [ExampleYAML] writes a commented example file, [EnvDocs] a Markdown table
// of the variables, [Fields] the key list for anything else, and
// [RegisterFlags] one flag per key on a [flag.FlagSet]. [ParseDotenv] parses
// .env text without touching the process environment.
//
// # Zero values and concurrency
//
// The zero [Options] loads defaults only. Load keeps no state between calls
// and is safe for concurrent use when the functions in its Options are.
// Configuration is read once: there is no file watching or reloading.
// [Secret], [Duration] and [ByteSize] are plain values, safe to share.
package config
