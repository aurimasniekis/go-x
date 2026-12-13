package buildinfo

import (
	"runtime"
	"runtime/debug"
	"testing"
)

const rev = "0123456789abcdef0123456789abcdef01234567"

// fakeReader returns a build info reader that reports bi, or no build info
// when bi is nil.
func fakeReader(bi *debug.BuildInfo) func() (*debug.BuildInfo, bool) {
	return func() (*debug.BuildInfo, bool) { return bi, bi != nil }
}

// vcsBuild is the build info of go build inside a Git checkout.
func vcsBuild(modified string) *debug.BuildInfo {
	return &debug.BuildInfo{
		GoVersion: "go1.99.0",
		Path:      "example.com/app/cmd/tool",
		Main:      debug.Module{Path: "example.com/app", Version: "(devel)"},
		Settings: []debug.BuildSetting{
			{Key: "-buildmode", Value: "exe"},
			{Key: "vcs", Value: "git"},
			{Key: "vcs.revision", Value: rev},
			{Key: "vcs.time", Value: "2026-01-02T03:04:05Z"},
			{Key: "vcs.modified", Value: modified},
		},
	}
}

func TestRead(t *testing.T) {
	t.Parallel()

	platform := runtime.GOOS + "/" + runtime.GOARCH

	tests := []struct {
		name                                string
		bi                                  *debug.BuildInfo
		argName, argVer, argCommit, argDate string
		want                                Info
	}{
		{
			name: "no build info, nothing passed",
			want: Info{Version: DevVersion},
		},
		{
			name:    "no build info, values passed",
			argName: "tool", argVer: "v1.2.3", argCommit: "abc", argDate: "2026-01-01",
			want: Info{Name: "tool", Version: "v1.2.3", Commit: "abc", Date: "2026-01-01"},
		},
		{
			name: "vcs build fills blanks",
			bi:   vcsBuild("false"),
			want: Info{Name: "tool", Version: DevVersion, Commit: rev, Date: "2026-01-02T03:04:05Z"},
		},
		{
			name: "modified tree",
			bi:   vcsBuild("true"),
			want: Info{Name: "tool", Version: DevVersion, Commit: rev, Date: "2026-01-02T03:04:05Z", Modified: true},
		},
		{
			name:      "passed commit matching the build keeps modified",
			bi:        vcsBuild("true"),
			argCommit: rev,
			want:      Info{Name: "tool", Version: DevVersion, Commit: rev, Date: "2026-01-02T03:04:05Z", Modified: true},
		},
		{
			name:      "passed commit differing from the build drops modified and date",
			bi:        vcsBuild("true"),
			argCommit: "fedcba",
			want:      Info{Name: "tool", Version: DevVersion, Commit: "fedcba"},
		},
		{
			name:      "passed commit differing from the build keeps passed date",
			bi:        vcsBuild("false"),
			argCommit: "fedcba",
			argDate:   "2026-01-01",
			want:      Info{Name: "tool", Version: DevVersion, Commit: "fedcba", Date: "2026-01-01"},
		},
		{
			name:      "passed commit matching the build gets vcs.time",
			bi:        vcsBuild("false"),
			argCommit: rev,
			want:      Info{Name: "tool", Version: DevVersion, Commit: rev, Date: "2026-01-02T03:04:05Z"},
		},
		{
			name:    "passed values win",
			bi:      vcsBuild("false"),
			argName: "other", argVer: "v2.0.0", argCommit: "abc", argDate: "yesterday",
			want: Info{Name: "other", Version: "v2.0.0", Commit: "abc", Date: "yesterday"},
		},
		{
			name: "go install module@version",
			bi: &debug.BuildInfo{
				Path: "example.com/tool/v2",
				Main: debug.Module{Path: "example.com/tool/v2", Version: "v2.3.4"},
			},
			want: Info{Name: "tool", Version: "v2.3.4"},
		},
		{
			name: "version derived from tags",
			bi: &debug.BuildInfo{
				Path: "example.com/tool",
				Main: debug.Module{Path: "example.com/tool", Version: "v1.0.1-0.20260102030405-0123456789ab+dirty"},
			},
			want: Info{Name: "tool", Version: "v1.0.1-0.20260102030405-0123456789ab+dirty"},
		},
		{
			name: "go run of loose files",
			bi:   &debug.BuildInfo{Path: "command-line-arguments"},
			want: Info{Version: DevVersion},
		},
		{
			name: "modified without revision",
			bi: &debug.BuildInfo{
				Path:     "tool",
				Settings: []debug.BuildSetting{{Key: "vcs.modified", Value: "true"}},
			},
			want: Info{Name: "tool", Version: DevVersion},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := read(fakeReader(tt.bi), tt.argName, tt.argVer, tt.argCommit, tt.argDate)

			want := tt.want
			want.GoVersion = runtime.Version()
			want.Platform = platform

			if got != want {
				t.Errorf("read() = %#v, want %#v", got, want)
			}
		})
	}
}

func TestReadNilBuildInfo(t *testing.T) {
	t.Parallel()

	got := read(func() (*debug.BuildInfo, bool) { return nil, true }, "", "", "", "")
	if got.Version != DevVersion || got.Name != "" {
		t.Errorf("read() = %#v, want only defaults", got)
	}
}

func TestProgramName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, path, want string
	}{
		{name: "empty", path: "", want: ""},
		{name: "loose files", path: "command-line-arguments", want: ""},
		{name: "single element", path: "tool", want: "tool"},
		{name: "cmd dir", path: "example.com/app/cmd/tool", want: "tool"},
		{name: "major suffix", path: "example.com/tool/v2", want: "tool"},
		{name: "major suffix v10", path: "example.com/tool/v10", want: "tool"},
		{name: "v1 is a name", path: "example.com/tool/v1", want: "v1"},
		{name: "v0 is a name", path: "example.com/tool/v0", want: "v0"},
		{name: "not a version", path: "example.com/tool/v2x", want: "v2x"},
		{name: "bare v", path: "example.com/v", want: "v"},
		{name: "major suffix alone", path: "v2", want: "v2"},
		{name: "rooted major suffix", path: "/v2", want: "v2"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := programName(tt.path); got != tt.want {
				t.Errorf("programName(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

func TestModuleVersion(t *testing.T) {
	t.Parallel()

	bi := &debug.BuildInfo{
		Path: "example.com/app/cmd/tool",
		Main: debug.Module{Path: "example.com/app", Version: "v1.0.0"},
		Deps: []*debug.Module{
			nil,
			{Path: "example.com/lib", Version: "v1.4.0"},
			{
				Path: "example.com/forked", Version: "v1.0.0",
				Replace: &debug.Module{Path: "example.com/fork", Version: "v1.0.1"},
			},
			{
				Path: "example.com/local", Version: "v0.3.0",
				Replace: &debug.Module{Path: "../local"},
			},
			{Path: "example.com/devel", Version: "(devel)"},
		},
	}
	devel := &debug.BuildInfo{Main: debug.Module{Path: "example.com/app", Version: "(devel)"}}

	tests := []struct {
		name   string
		bi     *debug.BuildInfo
		module string
		want   string
	}{
		{name: "dependency", bi: bi, module: "example.com/lib", want: "v1.4.0"},
		{name: "replaced by module", bi: bi, module: "example.com/forked", want: "v1.0.1"},
		{name: "replaced by directory", bi: bi, module: "example.com/local", want: ""},
		{name: "devel dependency", bi: bi, module: "example.com/devel", want: ""},
		{name: "main module", bi: bi, module: "example.com/app", want: "v1.0.0"},
		{name: "devel main module", bi: devel, module: "example.com/app", want: ""},
		{name: "not linked", bi: bi, module: "example.com/missing", want: ""},
		{name: "replacement path is not the module", bi: bi, module: "example.com/fork", want: ""},
		{name: "empty path", bi: bi, module: "", want: ""},
		{name: "no build info", bi: nil, module: "example.com/lib", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := moduleVersion(fakeReader(tt.bi), tt.module); got != tt.want {
				t.Errorf("moduleVersion(%q) = %q, want %q", tt.module, got, tt.want)
			}
		})
	}
}
