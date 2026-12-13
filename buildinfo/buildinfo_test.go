package buildinfo_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/buildinfo"
)

const fullCommit = "0123456789abcdef0123456789abcdef01234567"

func sample() buildinfo.Info {
	return buildinfo.Info{
		Name:      "tool",
		Version:   "v1.2.3",
		Commit:    fullCommit,
		Date:      "2026-01-02T03:04:05Z",
		GoVersion: "go1.27.1",
		Platform:  "linux/amd64",
	}
}

func TestReadRuntimeFields(t *testing.T) {
	t.Parallel()

	info := buildinfo.Read("tool", "v1.2.3", "abc", "2026-01-02")

	want := buildinfo.Info{
		Name:      "tool",
		Version:   "v1.2.3",
		Commit:    "abc",
		Date:      "2026-01-02",
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
	}
	if info != want {
		t.Errorf("Read() = %#v, want %#v", info, want)
	}
}

func TestReadFallback(t *testing.T) {
	t.Parallel()

	// A test binary has build info whose main module version is "(devel)".
	info := buildinfo.Read("", "", "", "")
	if info.Version == "" || info.Version == "(devel)" {
		t.Errorf("Read().Version = %q, want a known version or %q", info.Version, buildinfo.DevVersion)
	}

	if info.Name == "" {
		t.Error("Read().Name is empty, want the test binary's package name")
	}
}

func TestInfoString(t *testing.T) {
	t.Parallel()

	modified := sample()
	modified.Modified = true

	shortCommit := sample()
	shortCommit.Commit = "abc"

	tests := []struct {
		name string
		info buildinfo.Info
		want string
	}{
		{name: "zero", want: ""},
		{
			name: "full",
			info: sample(),
			want: "tool v1.2.3 (commit 0123456789ab, 2026-01-02T03:04:05Z, go1.27.1, linux/amd64)",
		},
		{
			name: "modified",
			info: modified,
			want: "tool v1.2.3 (commit 0123456789ab, modified, 2026-01-02T03:04:05Z, go1.27.1, linux/amd64)",
		},
		{
			name: "short commit kept",
			info: shortCommit,
			want: "tool v1.2.3 (commit abc, 2026-01-02T03:04:05Z, go1.27.1, linux/amd64)",
		},
		{name: "name only", info: buildinfo.Info{Name: "tool"}, want: "tool"},
		{name: "version only", info: buildinfo.Info{Version: "dev"}, want: "dev"},
		{name: "details only", info: buildinfo.Info{Platform: "linux/arm64"}, want: "(linux/arm64)"},
		{
			name: "no commit",
			info: buildinfo.Info{Name: "tool", Version: "dev", GoVersion: "go1.27.1", Platform: "linux/amd64"},
			want: "tool dev (go1.27.1, linux/amd64)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := tt.info.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInfoUserAgent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		appName, ver string
		want         string
	}{
		{name: "plain", appName: "tool", ver: "v1.2.3", want: "tool/v1.2.3"},
		{
			name: "pseudo-version", appName: "tool", ver: "v1.0.1-0.20260102030405-0123456789ab+dirty",
			want: "tool/v1.0.1-0.20260102030405-0123456789ab+dirty",
		},
		{name: "no version", appName: "tool", want: "tool"},
		{name: "no name", ver: "v1", want: "unknown/v1"},
		{name: "zero", want: "unknown"},
		{name: "spaces and slashes", appName: "my tool", ver: "v1/2 (beta)", want: "my-tool/v1-2--beta-"},
		{name: "non-ASCII is one dash per character", appName: "tööl", ver: "v1", want: "t--l/v1"},
		{name: "invalid UTF-8", appName: "a\xffb", want: "a-b"},
		{name: "control characters", appName: "a\r\nb", want: "a--b"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			info := buildinfo.Info{Name: tt.appName, Version: tt.ver}
			if got := info.UserAgent(); got != tt.want {
				t.Errorf("UserAgent() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPrint(t *testing.T) {
	t.Parallel()

	modified := sample()
	modified.Modified = true

	tests := []struct {
		name   string
		info   buildinfo.Info
		asJSON bool
		want   string
	}{
		{
			name: "text",
			info: sample(),
			want: "tool v1.2.3 (commit 0123456789ab, 2026-01-02T03:04:05Z, go1.27.1, linux/amd64)\n",
		},
		{
			name:   "json",
			info:   modified,
			asJSON: true,
			want: `{"name":"tool","version":"v1.2.3","commit":"` + fullCommit +
				`","date":"2026-01-02T03:04:05Z","modified":true,"go_version":"go1.27.1","platform":"linux/amd64"}` + "\n",
		},
		{
			name:   "json zero keeps required keys",
			asJSON: true,
			want:   `{"version":"","go_version":"","platform":""}` + "\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			if err := buildinfo.Print(&buf, tt.info, tt.asJSON); err != nil {
				t.Fatalf("Print() error = %v", err)
			}

			if got := buf.String(); got != tt.want {
				t.Errorf("Print() wrote %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPrintJSONRoundTrip(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	if err := buildinfo.Print(&buf, sample(), true); err != nil {
		t.Fatal(err)
	}

	var got buildinfo.Info
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}

	if got != sample() {
		t.Errorf("round trip = %#v, want %#v", got, sample())
	}
}

var errWrite = errors.New("disk full")

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errWrite }

func TestPrintWriteError(t *testing.T) {
	t.Parallel()

	for _, asJSON := range []bool{false, true} {
		err := buildinfo.Print(failWriter{}, sample(), asJSON)
		if !errors.Is(err, errWrite) {
			t.Errorf("Print(asJSON=%v) error = %v, want %v", asJSON, err, errWrite)
		}

		if err != nil && !strings.HasPrefix(err.Error(), "buildinfo: ") {
			t.Errorf("Print(asJSON=%v) error = %q, want a buildinfo: prefix", asJSON, err)
		}
	}
}

func TestModuleVersionNotLinked(t *testing.T) {
	t.Parallel()

	if got := buildinfo.ModuleVersion("example.com/not/linked"); got != "" {
		t.Errorf("ModuleVersion() = %q, want empty", got)
	}

	// The test binary's main module is this one, built at "(devel)".
	if got := buildinfo.ModuleVersion("github.com/aurimasniekis/go-x/buildinfo"); got != "" {
		t.Errorf("ModuleVersion(main) = %q, want empty for (devel)", got)
	}
}
