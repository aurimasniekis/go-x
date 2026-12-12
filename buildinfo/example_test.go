package buildinfo_test

import (
	"fmt"
	"net/http"
	"os"

	"github.com/aurimasniekis/go-x/buildinfo"
)

// Read takes what the main package knows, usually from -ldflags
// "-X main.version=v1.2.3 -X main.commit=... -X main.date=...", and fills
// anything left blank from the Go build info. Go version and platform always
// describe the running binary.
func ExampleRead() {
	// In a real main package these are variables set by the linker.
	version, commit, date := "v1.2.3", "0123456789abcdef0123456789abcdef01234567", "2026-01-02T03:04:05Z"

	info := buildinfo.Read("tool", version, commit, date)

	fmt.Println(info.Name, info.Version, info.Commit[:7], info.Date)
	// Output: tool v1.2.3 0123456 2026-01-02T03:04:05Z
}

// String renders the one line a --version flag prints. The commit is cut to
// 12 characters.
func ExampleInfo_String() {
	info := buildinfo.Info{
		Name:      "tool",
		Version:   "v1.2.3",
		Commit:    "0123456789abcdef0123456789abcdef01234567",
		Date:      "2026-01-02T03:04:05Z",
		GoVersion: "go1.27.1",
		Platform:  "linux/amd64",
	}

	fmt.Println(info)
	// Output: tool v1.2.3 (commit 0123456789ab, 2026-01-02T03:04:05Z, go1.27.1, linux/amd64)
}

// Print backs a version command: one line for people, JSON for scripts.
func ExamplePrint() {
	info := buildinfo.Info{
		Name:      "tool",
		Version:   "v1.2.3",
		Commit:    "0123456789abcdef0123456789abcdef01234567",
		Modified:  true,
		GoVersion: "go1.27.1",
		Platform:  "linux/amd64",
	}

	asJSON := true // from a --json flag

	if err := buildinfo.Print(os.Stdout, info, asJSON); err != nil {
		fmt.Println(err)
	}
	// Output: {"name":"tool","version":"v1.2.3","commit":"0123456789abcdef0123456789abcdef01234567","modified":true,"go_version":"go1.27.1","platform":"linux/amd64"}
}

// UserAgent gives a valid HTTP User-Agent product. Append a comment with a
// contact URL to make the client easy to identify.
func ExampleInfo_UserAgent() {
	info := buildinfo.Info{Name: "tool", Version: "v1.2.3"}

	header := http.Header{}
	header.Set("User-Agent", info.UserAgent()+" (+https://example.com/tool)")

	fmt.Println(header.Get("User-Agent"))
	// Output: tool/v1.2.3 (+https://example.com/tool)
}

// ModuleVersion reports the version of a module linked into the binary, such
// as a client library, or "" when it is not linked or its version is
// unknown.
func ExampleModuleVersion() {
	v := buildinfo.ModuleVersion("example.com/not/linked")

	fmt.Printf("%q\n", v)
	// Output: ""
}
