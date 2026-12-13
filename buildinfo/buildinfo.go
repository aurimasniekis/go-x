package buildinfo

import (
	"encoding/json"
	"fmt"
	"io"
	"path"
	"runtime"
	"runtime/debug"
	"strings"
	"unicode/utf8"
)

// DevVersion is the version [Read] reports when neither the caller nor the
// Go build info knows one, for example for a binary built with go build
// from a working tree that has no tags.
const DevVersion = "dev"

// shortCommit is how many characters of a commit hash [Info.String] shows.
const shortCommit = 12

// Info describes a binary: what it is, which source it was built from and
// what it runs on. The JSON keys are name, version, commit, date, modified,
// go_version and platform; empty fields other than version, go_version and
// platform are left out.
//
// Info is a plain value: copying it is cheap and its methods are safe for
// concurrent use.
type Info struct {
	// Name is the program name, such as "tool".
	Name string `json:"name,omitempty"`
	// Version is the release version, such as "v1.2.3", or [DevVersion].
	Version string `json:"version"`
	// Commit is the full revision of the source, such as a 40-character
	// Git commit hash.
	Commit string `json:"commit,omitempty"`
	// Date is when the source was committed or the binary was built, in
	// the form the caller passed or, from the build info, RFC 3339 in UTC.
	Date string `json:"date,omitempty"`
	// Modified reports that the binary was built from a working tree with
	// uncommitted changes on top of Commit. Only the Go build info sets it.
	Modified bool `json:"modified,omitempty"`
	// GoVersion is the Go release that built the binary, such as "go1.27.1".
	GoVersion string `json:"go_version"`
	// Platform is the operating system and architecture, such as
	// "linux/amd64".
	Platform string `json:"platform"`
}

// Read returns the [Info] of the running binary. Pass the values your main
// package received, usually through -ldflags "-X main.version=..."; pass ""
// for anything you don't know. Read fills each blank from the build info
// the Go toolchain embeds (see [debug.ReadBuildInfo]):
//
//   - name: the last element of the main package path ("tool" for
//     example.com/app/cmd/tool); left empty for go run of loose files;
//   - version: the main module version, set by go install module@version
//     and, since Go 1.24, derived from VCS tags by go build; [DevVersion]
//     when there is none or it is "(devel)";
//   - commit: the vcs.revision build setting, which go build records inside
//     a Git, Mercurial, Fossil or Bazaar checkout unless -buildvcs=false;
//   - date: the vcs.time build setting, the time of vcs.revision, but only
//     when the reported commit is that revision. A commit passed in that
//     differs from it leaves the date blank.
//
// Modified is true when the build info says the working tree was modified
// and its revision is the reported commit. GoVersion and Platform always
// describe the running binary ([runtime.Version], GOOS/GOARCH).
//
// Values passed in are used as given, never checked or rewritten. Read never
// fails: a binary without build info gets the passed values, [DevVersion]
// and the runtime fields.
func Read(name, version, commit, date string) Info {
	return read(debug.ReadBuildInfo, name, version, commit, date)
}

// read is Read with the build info reader injected, for tests.
func read(readBuildInfo func() (*debug.BuildInfo, bool), name, version, commit, date string) Info {
	info := Info{
		Name:      name,
		Version:   version,
		Commit:    commit,
		Date:      date,
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
	}

	if bi, ok := readBuildInfo(); ok && bi != nil {
		fill(&info, bi)
	}

	if info.Version == "" {
		info.Version = DevVersion
	}

	return info
}

// fill sets the blank fields of info from bi.
func fill(info *Info, bi *debug.BuildInfo) {
	if info.Name == "" {
		info.Name = programName(bi.Path)
	}

	if info.Version == "" {
		info.Version = knownVersion(bi.Main.Version)
	}

	var revision, revisionTime, modified string

	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.time":
			revisionTime = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}

	if info.Commit == "" {
		info.Commit = revision
	}

	// vcs.time is the time of vcs.revision. It describes the reported commit
	// only when that is the revision, so a commit passed in from elsewhere
	// keeps its date blank.
	sameCommit := revision != "" && revision == info.Commit

	if info.Date == "" && sameCommit {
		info.Date = revisionTime
	}

	info.Modified = modified == "true" && sameCommit
}

// programName returns the name go install would give the binary of the
// main package at pkgPath, or "" when there is none.
func programName(pkgPath string) string {
	// go run of loose files builds a package with this path.
	if pkgPath == "" || pkgPath == "command-line-arguments" {
		return ""
	}

	name := path.Base(pkgPath)

	// go install example.com/tool/v2 installs "tool", not "v2".
	if isMajorSuffix(name) {
		if dir := path.Dir(pkgPath); dir != "." && dir != "/" {
			name = path.Base(dir)
		}
	}

	return name
}

// isMajorSuffix reports whether s is a major version path element, "v2" or
// higher.
func isMajorSuffix(s string) bool {
	if len(s) < 2 || s[0] != 'v' || s[1] < '1' || s[1] > '9' {
		return false
	}

	for i := 2; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}

	return s != "v1"
}

// knownVersion returns v, or "" for the placeholder the toolchain records
// when it knows no version.
func knownVersion(v string) string {
	if v == "(devel)" {
		return ""
	}

	return v
}

// String returns the info on one line, for a --version flag or a log line:
//
//	tool v1.2.3 (commit 0123456789ab, 2026-01-02T03:04:05Z, go1.27.1, linux/amd64)
//
// The commit is cut to 12 characters and followed by ", modified" when
// Modified is set. Empty fields are left out, as are the parentheses when
// all of them are empty.
func (i Info) String() string {
	var b strings.Builder

	b.WriteString(i.Name)

	if i.Version != "" {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}

		b.WriteString(i.Version)
	}

	details := make([]string, 0, 5)

	if i.Commit != "" {
		details = append(details, "commit "+short(i.Commit))
	}

	if i.Modified {
		details = append(details, "modified")
	}

	for _, s := range [...]string{i.Date, i.GoVersion, i.Platform} {
		if s != "" {
			details = append(details, s)
		}
	}

	if len(details) > 0 {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}

		b.WriteString("(" + strings.Join(details, ", ") + ")")
	}

	return b.String()
}

// short returns the first 12 characters of a commit hash.
func short(commit string) string {
	if len(commit) > shortCommit {
		return commit[:shortCommit]
	}

	return commit
}

// UserAgent returns an HTTP User-Agent product for the binary, "name/version"
// as RFC 9110 section 10.1.5 defines it, such as "tool/v1.2.3". Characters a
// product token may not contain (spaces, slashes, parentheses, non-ASCII,
// ...) become "-". An empty Name becomes "unknown"; an empty Version is left
// out together with its slash.
//
// To identify further, append a comment: info.UserAgent() +
// " (+https://example.com/tool)".
func (i Info) UserAgent() string {
	name := token(i.Name)
	if name == "" {
		name = "unknown"
	}

	if v := token(i.Version); v != "" {
		return name + "/" + v
	}

	return name
}

// token replaces every character of s that is not an RFC 9110 tchar with
// "-".
func token(s string) string {
	var b strings.Builder

	b.Grow(len(s))

	for i := 0; i < len(s); {
		if c := s[i]; isTokenChar(c) {
			b.WriteByte(c)
			i++

			continue
		}

		// One "-" per invalid character, not per byte of its UTF-8 form.
		_, size := utf8.DecodeRuneInString(s[i:])
		b.WriteByte('-')
		i += size
	}

	return b.String()
}

// isTokenChar reports whether c is an RFC 9110 tchar.
func isTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}

	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// Print writes info to w: [Info.String] and a newline, or, when asJSON is
// true, the info as one line of JSON (see [Info] for the keys). It returns
// the error from writing to w.
func Print(w io.Writer, info Info, asJSON bool) error {
	if asJSON {
		if err := json.NewEncoder(w).Encode(info); err != nil {
			return fmt.Errorf("buildinfo: write json: %w", err)
		}

		return nil
	}

	if _, err := fmt.Fprintln(w, info.String()); err != nil {
		return fmt.Errorf("buildinfo: write: %w", err)
	}

	return nil
}

// ModuleVersion returns the version of the module at modulePath that the
// running binary was built with, such as "v1.4.0", or "" when the binary has
// no build info, does not contain the module, or its version is unknown.
//
// When the main module requires the module through a replace directive,
// ModuleVersion returns the replacement's version, which is "" for a
// replacement by a local directory. For the main module itself it returns
// the main module version, or "" when that is "(devel)".
//
// Use it to report the version of a library a program links, for example in
// a User-Agent or a version command.
func ModuleVersion(modulePath string) string {
	return moduleVersion(debug.ReadBuildInfo, modulePath)
}

// moduleVersion is ModuleVersion with the build info reader injected.
func moduleVersion(readBuildInfo func() (*debug.BuildInfo, bool), modulePath string) string {
	bi, ok := readBuildInfo()
	if !ok || bi == nil || modulePath == "" {
		return ""
	}

	if bi.Main.Path == modulePath {
		return knownVersion(bi.Main.Version)
	}

	for _, dep := range bi.Deps {
		if dep == nil || dep.Path != modulePath {
			continue
		}

		if dep.Replace != nil {
			return knownVersion(dep.Replace.Version)
		}

		return knownVersion(dep.Version)
	}

	return ""
}
