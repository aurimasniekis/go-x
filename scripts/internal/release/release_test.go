package release_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/mod/module"
	modzip "golang.org/x/mod/zip"

	"github.com/aurimasniekis/go-x/scripts/internal/release"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/repotest"
)

func TestParseTag(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in      string
		want    release.Tag
		wantErr bool
	}{
		{"ulid/v0.1.0", release.Tag{Module: "ulid", Version: "v0.1.0"}, false},
		{"llm/v2.3.4", release.Tag{Module: "llm", Version: "v2.3.4"}, false},
		{"ulid/v0.1.0-rc.1", release.Tag{Module: "ulid", Version: "v0.1.0-rc.1"}, false},
		{"ulid/0.1.0", release.Tag{}, true},
		{"ulid/v0.1", release.Tag{}, true},
		{"v0.1.0", release.Tag{}, true},
		{"/v0.1.0", release.Tag{}, true},
		{"claude/headless/v0.1.0", release.Tag{Module: "claude/headless", Version: "v0.1.0"}, false},
		{"herdr/core/v2.0.0", release.Tag{Module: "herdr/core", Version: "v2.0.0"}, false},
		{"claude/headless/", release.Tag{}, true},
	}
	for _, tt := range tests {
		got, err := release.ParseTag(tt.in)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("ParseTag(%q) = %v, %v; want %v, err %v", tt.in, got, err, tt.want, tt.wantErr)
		}
		if err == nil && got.String() != tt.in {
			t.Errorf("Tag.String() = %q, want %q", got.String(), tt.in)
		}
	}
}

func TestVersionHelpers(t *testing.T) {
	t.Parallel()
	if v, err := release.NormalizeVersion("1.2.3"); err != nil || v != "v1.2.3" {
		t.Errorf("NormalizeVersion(1.2.3) = %q, %v", v, err)
	}
	if _, err := release.NormalizeVersion("1.2"); err == nil {
		t.Error("NormalizeVersion(1.2) succeeded")
	}
	m := &repo.Manifest{Root: "example.com/x"}
	for v, want := range map[string]string{"v0.3.0": "example.com/x/ulid", "v1.0.0": "example.com/x/ulid", "v2.1.0": "example.com/x/ulid/v2"} {
		if got := release.ImportPath(m, "ulid", v); got != want {
			t.Errorf("ImportPath(%s) = %q, want %q", v, got, want)
		}
	}
	if release.MajorNumber("v3.1.0") != 3 || release.MajorNumber("v0.9.0") != 0 {
		t.Error("MajorNumber is wrong")
	}
}

func TestLatestTag(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	if got, err := release.LatestTag(t.Context(), f.Root, "ulid"); err != nil || got != "" {
		t.Errorf("LatestTag(no tags) = %q, %v", got, err)
	}
	for _, tag := range []string{"ulid/v0.1.0", "ulid/v0.10.0", "ulid/v0.9.0", "ulid/v1.0.0-rc.1", "ulidx/v9.0.0", "ulid/bogus"} {
		f.Git("tag", tag)
	}
	if got, err := release.LatestTag(t.Context(), f.Root, "ulid"); err != nil || got != "v0.10.0" {
		t.Errorf("LatestTag = %q, %v; want v0.10.0 (semver order, no prereleases, no other modules)", got, err)
	}
	if !release.TagExists(t.Context(), f.Root, release.Tag{Module: "ulid", Version: "v0.9.0"}) ||
		release.TagExists(t.Context(), f.Root, release.Tag{Module: "ulid", Version: "v0.2.0"}) {
		t.Error("TagExists is wrong")
	}
}

func TestVerdictAndRequiredBump(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		res           release.APIResult
		allowBreaking bool
		wantOK        bool
		wantBump      release.Bump
	}{
		{"unreleased", release.APIResult{}, false, true, release.BumpNone},
		{"no changes", release.APIResult{Base: "v1.2.0"}, false, true, release.BumpPatch},
		{"additions", release.APIResult{Base: "v1.2.0", Compatible: []string{"F: added"}}, false, true, release.BumpMinor},
		{"breaking v0", release.APIResult{Base: "v0.4.0", Incompatible: []string{"F: removed"}}, false, true, release.BumpMinor},
		{"breaking v1", release.APIResult{Base: "v1.0.0", Incompatible: []string{"F: removed"}}, false, false, release.BumpMajor},
		{"breaking v1 declared", release.APIResult{Base: "v1.0.0", Incompatible: []string{"F: removed"}}, true, true, release.BumpMajor},
		{"new major path", release.APIResult{Base: "v1.4.0", PathChanged: true}, false, true, release.BumpPatch},
	}
	for _, tt := range tests {
		ok, note := tt.res.Verdict(tt.allowBreaking)
		if ok != tt.wantOK || note == "" {
			t.Errorf("%s: Verdict = %v, %q; want ok=%v", tt.name, ok, note, tt.wantOK)
		}
		if got := tt.res.RequiredBump(); got != tt.wantBump {
			t.Errorf("%s: RequiredBump = %v, want %v", tt.name, got, tt.wantBump)
		}
	}
	if release.BumpMajor.String() != "major" || release.Bump(9).String() != "Bump(9)" {
		t.Error("Bump.String is wrong")
	}
}

func TestMarkdown(t *testing.T) {
	t.Parallel()
	md := release.Markdown([]release.APIResult{
		{Module: "auth", Base: "v1.0.0", Incompatible: []string{"Login: removed"}, Compatible: []string{"Logout: added"}},
		{Module: "ulid"},
	}, false)
	for _, want := range []string{"| `auth` | v1.0.0 | ❌", "| `ulid` | — | ✅", "- ❌ Login: removed", "- ➕ Logout: added"} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown() missing %q:\n%s", want, md)
		}
	}
	if !strings.Contains(release.Markdown(nil, false), "No modules changed") {
		t.Error("Markdown(nil) does not say nothing changed")
	}
}

// needTool skips the test when a tool from .bin is not on PATH.
func needTool(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s not on PATH (run via `make scripts-check`)", name)
	}
}

// releasedModule creates a fixture with module "ulid" released as
// v0.1.0 (or v1.0.0) with an exported function F.
func releasedModule(t *testing.T, version string) *repotest.Fixture {
	t.Helper()
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.Write("ulid/api.go", "package ulid\n\n// F does nothing.\nfunc F() {}\n")
	f.Write("ulid/CHANGELOG.md", "# Changelog\n")
	f.Commit("feat(ulid): add F")
	f.Git("tag", "ulid/"+version)
	return f
}

func TestAPIDiff(t *testing.T) {
	t.Parallel()
	needTool(t, "apidiff")
	tests := []struct {
		name       string
		api        string
		wantIncomp []string
		wantComp   []string
	}{
		{"unchanged", "package ulid\n\n// F does nothing.\nfunc F() {}\n", nil, nil},
		{"added", "package ulid\n\n// F does nothing.\nfunc F() {}\n\n// G is new.\nfunc G() {}\n", nil, []string{"G: added"}},
		{"removed", "package ulid\n\n// G replaces F.\nfunc G() {}\n", []string{"F: removed"}, []string{"G: added"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := releasedModule(t, "v0.1.0")
			f.Write("ulid/api.go", tt.api)
			res, err := release.APIDiff(t.Context(), f.Root, f.Manifest, "ulid")
			if err != nil {
				t.Fatal(err)
			}
			if res.Base != "v0.1.0" {
				t.Errorf("Base = %q", res.Base)
			}
			if diff := cmp.Diff(tt.wantIncomp, res.Incompatible); diff != "" {
				t.Errorf("Incompatible (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tt.wantComp, res.Compatible); diff != "" {
				t.Errorf("Compatible (-want +got):\n%s", diff)
			}
			if out := f.Git("worktree", "list"); strings.Count(out, "\n") != 0 {
				t.Errorf("worktree left behind:\n%s", out)
			}
		})
	}
}

func TestAPIDiffUnreleasedAndNewMajor(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	res, err := release.APIDiff(t.Context(), f.Root, f.Manifest, "ulid")
	if err != nil || res.Base != "" {
		t.Errorf("APIDiff(unreleased) = %+v, %v", res, err)
	}

	f = releasedModule(t, "v1.0.0")
	f.Write("ulid/go.mod", "module example.com/x/ulid/v2\n\ngo 1.27.0\n")
	res, err = release.APIDiff(t.Context(), f.Root, f.Manifest, "ulid")
	if err != nil || !res.PathChanged {
		t.Errorf("APIDiff(new major path) = %+v, %v; want PathChanged", res, err)
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	needTool(t, "apidiff")
	needTool(t, "golangci-lint")
	tests := []struct {
		name    string
		mutate  func(f *repotest.Fixture)
		version string
		want    []string // substrings of the output
		ok      bool
	}{
		{
			name: "ready",
			mutate: func(f *repotest.Fixture) {
				f.Write("ulid/api.go", "package ulid\n\n// F does nothing.\nfunc F() {}\n\n// G is new.\nfunc G() {}\n")
				f.Write("ulid/CHANGELOG.md", "# Changelog\n\n## [0.2.0](https://example.com) (2026-12-12)\n")
				f.Commit("feat(ulid): add G")
			},
			version: "0.2.0",
			want:    []string{"✓ API changes fit the version bump (compatible additions since v0.1.0", "ready to release"},
			ok:      true,
		},
		{
			name: "bump too small, no changelog, dirty tree",
			mutate: func(f *repotest.Fixture) {
				f.Write("ulid/api.go", "package ulid\n\n// F does nothing.\nfunc F() {}\n\n// G is new.\nfunc G() {}\n")
				f.Commit("feat(ulid): add G")
				f.Write("ulid/untracked.txt", "x")
			},
			version: "0.1.1",
			want: []string{
				"✗ clean working tree",
				"needs at least a minor bump, but v0.1.0 -> v0.1.1 is a patch bump",
				"✗ CHANGELOG.md has an entry for the version",
				"3 check(s) failed",
			},
		},
		{
			name: "failing test shows its output",
			mutate: func(f *repotest.Fixture) {
				f.Write("ulid/fail_test.go", "package ulid\n\nimport \"testing\"\n\nfunc TestBoom(t *testing.T) { t.Fatal(\"boom-marker\") }\n")
				f.Write("ulid/CHANGELOG.md", "# Changelog\n\n## [0.1.1](https://example.com) (2026-12-12)\n")
				f.Commit("test(ulid): add a failing test")
			},
			version: "0.1.1",
			want:    []string{"✗ go test -race (GOWORK=off)", "boom-marker", "--- FAIL: TestBoom", "1 check(s) failed"},
		},
		{
			name:    "version not greater",
			mutate:  func(*repotest.Fixture) {},
			version: "0.1.0",
			want:    []string{"v0.1.0 is not greater than the latest release v0.1.0"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := releasedModule(t, "v0.1.0")
			tt.mutate(f)
			var out bytes.Buffer
			err := release.Check(t.Context(), f.Root, f.Manifest, release.CheckOptions{Module: "ulid", Version: tt.version, Out: &out})
			if tt.ok != (err == nil) {
				t.Fatalf("Check() error = %v, want ok=%v\n%s", err, tt.ok, out.String())
			}
			if err != nil && !errors.Is(err, release.ErrCheckFailed) {
				t.Fatalf("Check() error = %v, want ErrCheckFailed", err)
			}
			for _, w := range tt.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("output missing %q:\n%s", w, out.String())
				}
			}
		})
	}
}

func TestCheckSiblingRequirements(t *testing.T) {
	t.Parallel()
	needTool(t, "golangci-lint")
	f := releasedModule(t, "v0.1.0")
	f.AddModule("auth", repo.Feature)
	f.Write("auth/go.mod", "module example.com/x/auth\n\ngo 1.27.0\n\nrequire example.com/x/ulid v0.0.0-20260101000000-abcdefabcdef\n")
	f.Write("ulid/more.go", "package ulid\n")
	f.Commit("auth")
	var out bytes.Buffer
	err := release.Check(t.Context(), f.Root, f.Manifest, release.CheckOptions{Module: "auth", Version: "0.1.0", SkipClean: true, Out: &out})
	if !errors.Is(err, release.ErrCheckFailed) || !strings.Contains(out.String(), "a pseudo-version of unreleased code") {
		t.Errorf("Check() = %v, output:\n%s", err, out.String())
	}

	f.Write("auth/go.mod", "module example.com/x/auth\n\ngo 1.27.0\n\nrequire example.com/x/ulid v0.0.9\n")
	out.Reset()
	_ = release.Check(t.Context(), f.Root, f.Manifest, release.CheckOptions{Module: "auth", Version: "0.1.0", SkipClean: true, Out: &out})
	if !strings.Contains(out.String(), "tag ulid/v0.0.9 does not exist") {
		t.Errorf("missing tag not reported:\n%s", out.String())
	}

	f.Write("auth/go.mod", "module example.com/x/auth\n\ngo 1.27.0\n\nrequire example.com/x/ghost v0.2.0\n")
	out.Reset()
	_ = release.Check(t.Context(), f.Root, f.Manifest, release.CheckOptions{Module: "auth", Version: "0.1.0", SkipClean: true, Out: &out})
	if strings.Contains(out.String(), "does not exist") || strings.Contains(out.String(), "pseudo-version") {
		t.Errorf("retired module requirement was checked as a sibling:\n%s", out.String())
	}

	f.Write("auth/go.mod", "module example.com/x/auth\n\ngo 1.27.0\n\nrequire example.com/x/ulid v0.1.0\n")
	out.Reset()
	_ = release.Check(t.Context(), f.Root, f.Manifest, release.CheckOptions{Module: "auth", Version: "0.1.0", SkipClean: true, Out: &out})
	if !strings.Contains(out.String(), "ulid has 1 unreleased commit(s) since v0.1.0") {
		t.Errorf("unreleased sibling changes not noted:\n%s", out.String())
	}
}

func TestCheckVersionFromReleaseManifest(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	var out bytes.Buffer
	err := release.Check(t.Context(), f.Root, f.Manifest, release.CheckOptions{Module: "ulid", Out: &out})
	if err == nil || !strings.Contains(err.Error(), "no entry for \"ulid\"") {
		t.Errorf("Check() without version = %v", err)
	}
	if err := release.Check(t.Context(), f.Root, f.Manifest, release.CheckOptions{Module: "ghost", Out: &out}); err == nil {
		t.Error("Check(unknown module) succeeded")
	}
}

func TestVerify(t *testing.T) {
	t.Parallel()
	m := &repo.Manifest{Root: "example.com/x"}
	tag := release.Tag{Module: "ulid", Version: "v2.0.0"}
	calls := 0
	var gotArgs []string
	fake := func(_ context.Context, _ string, env []string, name string, args ...string) (string, error) {
		calls++
		gotArgs = append([]string{name}, args...)
		if !strings.Contains(strings.Join(env, " "), "GOPROXY=https://proxy.golang.org") {
			t.Errorf("env does not force the public proxy: %v", env)
		}
		if calls < 3 {
			return "", errors.New("not found: 404")
		}
		return `{"Path": "example.com/x/ulid/v2", "Version": "v2.0.0", "Time": "2026-12-12T00:00:00Z"}`, nil
	}
	var log strings.Builder
	v := release.Verifier{Run: fake, Attempts: 5, Delay: time.Millisecond, Out: func(f string, a ...any) { log.WriteString(f) }}
	info, err := v.Verify(t.Context(), m, tag)
	if err != nil || info.Version != "v2.0.0" || calls != 3 {
		t.Fatalf("Verify = %+v, %v after %d calls", info, err, calls)
	}
	if want := "go mod download -json example.com/x/ulid/v2@v2.0.0"; strings.Join(gotArgs, " ") != want {
		t.Errorf("command = %q, want %q", strings.Join(gotArgs, " "), want)
	}

	calls = 0
	v.Attempts = 2
	v.Run = func(context.Context, string, []string, string, ...string) (string, error) {
		calls++
		return `{"Version": "v2.0.0", "Error": "gone"}`, nil
	}
	if _, err := v.Verify(t.Context(), m, tag); err == nil || calls != 2 {
		t.Errorf("Verify(always failing) = %v after %d calls; want error after 2", err, calls)
	}

	// A failing go mod download -json reports the reason on stdout.
	v.Run = func(context.Context, string, []string, string, ...string) (string, error) {
		return `{"Version": "v2.0.0", "Error": "reading info: 404 Not Found: unknown revision ulid/v2.0.0"}`, errors.New("exit status 1")
	}
	if _, err := v.Verify(t.Context(), m, tag); err == nil || !strings.Contains(err.Error(), "unknown revision ulid/v2.0.0") || !strings.Contains(err.Error(), "re-run this job") {
		t.Errorf("Verify(unknown revision) = %v; want the proxy reason and a re-run hint", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	v.Attempts, v.Delay = 3, time.Hour
	if _, err := v.Verify(ctx, m, tag); !errors.Is(err, context.Canceled) {
		t.Errorf("Verify(canceled) = %v", err)
	}
}

func TestBumpSiblingErrors(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("auth", repo.Feature, "ulid")
	f.AddModule("ulid", repo.Foundation)
	if _, err := release.BumpSibling(t.Context(), f.Root, f.Manifest, "ghost", "", nil); err == nil {
		t.Error("unknown dep accepted")
	}
	if _, err := release.BumpSibling(t.Context(), f.Root, f.Manifest, "ulid", "", nil); err == nil || !strings.Contains(err.Error(), "no release yet") {
		t.Errorf("unreleased dep: %v", err)
	}
	if _, err := release.BumpSibling(t.Context(), f.Root, f.Manifest, "ulid", "1.x", nil); err == nil {
		t.Error("bad version accepted")
	}
	if _, err := release.BumpSibling(t.Context(), f.Root, f.Manifest, "ulid", "0.1.0", []string{"ulid"}); err == nil {
		t.Error("self-requirement accepted")
	}
	if got, err := release.BumpSibling(t.Context(), f.Root, f.Manifest, "auth", "0.1.0", nil); err != nil || len(got) != 0 {
		t.Errorf("no dependents: %v, %v", got, err)
	}
}

// TestBumpSiblingLocal bumps against a local file-based GOPROXY so no
// network is needed.
func TestBumpSiblingLocal(t *testing.T) {
	proxy := t.TempDir()
	modDir := filepath.Join(proxy, "example.com", "x", "ulid", "@v")
	if err := os.MkdirAll(modDir, 0o750); err != nil {
		t.Fatal(err)
	}
	f := repotest.New(t)
	f.AddModule("auth", repo.Feature, "ulid")
	f.AddModule("ulid", repo.Foundation)
	f.Write("auth/go.mod", "module example.com/x/auth\n\ngo 1.27.0\n")
	f.Write("auth/doc.go", "// Package auth is a fixture.\npackage auth\n\nimport _ \"example.com/x/ulid\"\n")
	writeProxyVersion(t, modDir, "v0.2.0")
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	t.Setenv("GONOSUMDB", "example.com")
	t.Setenv("GOFLAGS", "-mod=mod")
	updated, err := release.BumpSibling(t.Context(), f.Root, f.Manifest, "ulid", "v0.2.0", []string{"auth"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(f.Root, "auth", "go.mod"))
	if len(updated) != 1 || !strings.Contains(string(data), "example.com/x/ulid v0.2.0") {
		t.Errorf("auth/go.mod after bump:\n%s", data)
	}
}

func writeProxyVersion(t *testing.T, dir, version string) {
	t.Helper()
	files := map[string]string{
		"list":            version + "\n",
		version + ".info": `{"Version":"` + version + `","Time":"2026-12-12T00:00:00Z"}`,
		version + ".mod":  "module example.com/x/ulid\n\ngo 1.27.0\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	zipModule(t, filepath.Join(dir, version+".zip"), version)
}

// zipModule writes the module zip of example.com/x/ulid at version.
func zipModule(t *testing.T, path, version string) {
	t.Helper()
	src := t.TempDir()
	for name, content := range map[string]string{
		"go.mod": "module example.com/x/ulid\n\ngo 1.27.0\n",
		"doc.go": "// Package ulid is a fixture.\npackage ulid\n",
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := out.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := modzip.CreateFromDir(out, module.Version{Path: "example.com/x/ulid", Version: version}, src); err != nil {
		t.Fatal(err)
	}
}
