// Package buildinfo reports what a binary is and how it was built: its name,
// version, source commit, build date, Go version and platform, in one shape
// for every program.
//
// # Reading
//
// A main package declares variables for what the release build knows and
// passes them to [Read]:
//
//	var version, commit, date string // set with -ldflags "-X main.version=..."
//
//	info := buildinfo.Read("tool", version, commit, date)
//
// Nothing is linked into this package: the -X flags target the program's own
// main package, so go-x needs no build-time configuration. Every value left
// blank is filled from the build info the Go toolchain embeds in the binary
// ([runtime/debug.ReadBuildInfo]): the main package path for the name, the
// main module version (from go install module@version, or the VCS tag go
// build derives), and the vcs.revision, vcs.time and vcs.modified settings
// for the commit, the date and [Info.Modified]. A version that stays unknown
// is reported as [DevVersion].
//
// # Reporting
//
// [Info.String] gives one line for a --version flag, [Print] writes that line
// or JSON for a version command, and [Info.UserAgent] gives a valid HTTP
// User-Agent product such as "tool/v1.2.3". [ModuleVersion] reports the
// version of any module linked into the binary, such as a library whose
// version belongs in a User-Agent.
//
// # Zero value and concurrency
//
// The zero [Info] is valid: it prints as an empty string and its UserAgent is
// "unknown". Info is a plain value, and every function and method is safe
// for concurrent use. The package keeps no state; [Read] and [ModuleVersion]
// read the build info on every call, so call them once at start-up.
package buildinfo
