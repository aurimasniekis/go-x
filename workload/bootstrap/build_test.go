package bootstrap_test

import (
	"bytes"
	"debug/buildinfo"
	"debug/elf"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/build"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/manifest"
)

func TestBinariesAreStatic(t *testing.T) {
	t.Parallel()
	machines := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}
	for arch, machine := range machines {
		t.Run(arch, func(t *testing.T) {
			t.Parallel()
			content := contentOf(t, arch)
			f, err := elf.NewFile(bytes.NewReader(content))
			if err != nil {
				t.Fatal(err)
			}
			if f.Machine != machine || f.Type != elf.ET_EXEC {
				t.Errorf("machine %s, type %s", f.Machine, f.Type)
			}
			for _, p := range f.Progs {
				if p.Type == elf.PT_INTERP || p.Type == elf.PT_DYNAMIC {
					t.Errorf("program header %s: not static", p.Type)
				}
			}
			for _, s := range []string{".note.go.buildid", ".note.gnu.build-id"} {
				if f.Section(s) != nil {
					t.Errorf("section %s: the binary has a build ID", s)
				}
			}
			info, err := buildinfo.Read(bytes.NewReader(content))
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range info.Settings {
				if s.Key == "CGO_ENABLED" && s.Value != "0" {
					t.Errorf("CGO_ENABLED=%s", s.Value)
				}
			}

			a, err := bootstrap.Verify(bytes.NewReader(content), int64(len(content)))
			if err != nil {
				t.Fatal(err)
			}
			if a.Target != linux(arch) || a.Protocol != bootstrap.Protocol || a.Size != int64(len(content)) || a.Version == "" {
				t.Errorf("Verify = %+v", a)
			}
			checkContent(t, a, content)
		})
	}
}

// repositoryModules returns module and the modules of the repository that it
// requires, directly or not, and the go line of module.
func repositoryModules(t *testing.T, root, module string) (modules []string, goLine string) {
	t.Helper()
	const prefix = "github.com/aurimasniekis/go-x/"
	modules = []string{module}
	for i := 0; i < len(modules); i++ {
		content, err := os.ReadFile(filepath.Join(root, modules[i], "go.mod"))
		if err != nil {
			t.Skipf("needs the modules of the repository beside this one: %v", err)
		}
		for line := range strings.Lines(string(content)) {
			fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "require "))
			if len(fields) == 2 && fields[0] == "go" && i == 0 {
				goLine = "go " + fields[1]
			}
			if len(fields) < 2 || !strings.HasPrefix(fields[0], prefix) {
				continue
			}
			if name := strings.TrimPrefix(fields[0], prefix); !slices.Contains(modules, name) {
				modules = append(modules, name)
			}
		}
	}
	return modules, goLine
}

// The binaries do not depend on where their sources are. Each copy is built
// with its own cache, so that the second cannot reuse the first.
func TestBuildsAreIdenticalFromTwoDirectories(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	modules, goLine := repositoryModules(t, root, "workload/bootstrap")
	var work strings.Builder
	work.WriteString(goLine + "\n\nuse (\n")
	for _, m := range modules {
		work.WriteString("\t./" + m + "\n")
	}
	work.WriteString(")\n")

	var outputs [2]string
	for i := range outputs {
		source, out := filepath.Join(t.TempDir(), []string{"a", "another/longer/path"}[i]), t.TempDir()
		for _, m := range modules {
			if err := os.CopyFS(filepath.Join(source, m), os.DirFS(filepath.Join(root, m))); err != nil {
				t.Fatal(err)
			}
		}
		workFile := filepath.Join(source, "go.work")
		if err := os.WriteFile(workFile, []byte(work.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		env := []string{"GOWORK=" + workFile}
		if i == 1 {
			// An environment that would build something else if it counted.
			env = append(env, "GOCACHE="+filepath.Join(t.TempDir(), "cache"),
				"GOFLAGS="+buildFlags()+" -tags=other", "GOEXPERIMENT=fieldtrack", "GOFIPS140=latest",
				"GOAMD64=v3", "GOARM64=v9.0", "CGO_ENABLED=1")
		}
		err := runBuild(build.Options{Out: out, Dir: filepath.Join(source, "workload", "bootstrap"), Env: env})
		if err != nil {
			t.Fatal(err)
		}
		outputs[i] = out
	}

	names := []string{manifest.File}
	for _, arch := range build.Arches() {
		names = append(names, "bootstrap-linux-"+arch)
	}
	for _, name := range names {
		first, err := os.ReadFile(filepath.Join(outputs[0], name))
		if err != nil {
			t.Fatal(err)
		}
		second, err := os.ReadFile(filepath.Join(outputs[1], name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, second) {
			t.Errorf("%s differs between the two directories", name)
		}
	}
}

func TestBuildFails(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	stale := filepath.Join(out, manifest.File)
	if err := os.WriteFile(stale, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An empty directory is no module, so the go command fails.
	err := runBuild(build.Options{Out: out, Dir: t.TempDir(), Env: []string{"GOWORK=off"}})
	if !errors.Is(err, build.ErrBuild) {
		t.Fatalf("error = %v, want ErrBuild", err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the manifest of an earlier build is still there: %v", err)
	}
}
