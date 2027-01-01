package bootstrap_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/build"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/manifest"
)

// buildDir is where the binaries of this test run are, made by TestMain and
// filled by the first test that needs them.
var buildDir string

var buildOnce = sync.OnceValue(func() error {
	return runBuild(build.Options{Out: buildDir})
})

// buildMu lets one build run at a time: each starts a compiler per CPU.
var buildMu sync.Mutex

// buildTimeout bounds one build, also from an empty cache.
const buildTimeout = 3 * time.Minute

// buildFlags are the GOFLAGS of a build in a test: those of the caller, with
// a limit on parallel compilers if they have none.
func buildFlags() string {
	flags := os.Getenv("GOFLAGS")
	if !strings.Contains(flags, "-p=") {
		flags = strings.TrimSpace(flags + " -p=4")
	}
	return flags
}

// runBuild is build.Run with a deadline and without the network: the test
// binary was compiled from the same module cache, so nothing is looked up or
// downloaded. The entries of o.Env win over those set here. The context is not
// that of a test: the build that is shared outlives the test that starts it.
func runBuild(o build.Options) error {
	buildMu.Lock()
	defer buildMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), buildTimeout)
	defer cancel()
	o.Env = append([]string{"GOPROXY=off", "GOTOOLCHAIN=local", "GOFLAGS=" + buildFlags()}, o.Env...)
	return build.Run(ctx, o)
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "bootstrap-test-*")
	if err != nil {
		panic(err)
	}
	buildDir = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// built returns the directory with the binaries of both architectures.
func built(tb testing.TB) string {
	tb.Helper()
	if err := buildOnce(); err != nil {
		tb.Fatal(err)
	}
	return buildDir
}

// binary returns the content of the binary of arch.
func contentOf(tb testing.TB, arch string) []byte {
	tb.Helper()
	b, err := os.ReadFile(filepath.Join(built(tb), "bootstrap-linux-"+arch))
	if err != nil {
		tb.Fatal(err)
	}
	return b
}

// hostBinary returns the path of the binary that runs here.
func hostBinary(tb testing.TB) string {
	tb.Helper()
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		tb.Skip("the binary runs on linux/amd64 and linux/arm64")
	}
	return filepath.Join(built(tb), "bootstrap-linux-"+runtime.GOARCH)
}

// directory returns the files of a build, for a test to change.
func directory(tb testing.TB) (fstest.MapFS, manifest.Manifest) {
	tb.Helper()
	content, err := os.ReadFile(filepath.Join(built(tb), manifest.File))
	if err != nil {
		tb.Fatal(err)
	}
	var m manifest.Manifest
	if err := json.Unmarshal(content, &m); err != nil {
		tb.Fatal(err)
	}
	files := fstest.MapFS{manifest.File: {Data: content}}
	for _, b := range m.Binaries {
		files[b.File] = &fstest.MapFile{Data: bytes.Clone(contentOf(tb, b.Arch))}
	}
	return files, m
}

// describe records data as the content of the entry i of the manifest.
func describe(m *manifest.Manifest, i int, data []byte) {
	sum := sha256.Sum256(data)
	m.Binaries[i].Size, m.Binaries[i].SHA256 = int64(len(data)), hex.EncodeToString(sum[:])
}

func putManifest(tb testing.TB, files fstest.MapFS, m manifest.Manifest) {
	tb.Helper()
	content, err := json.Marshal(m)
	if err != nil {
		tb.Fatal(err)
	}
	files[manifest.File] = &fstest.MapFile{Data: content}
}

func linux(arch string) bootstrap.Target { return bootstrap.Target{OS: "linux", Arch: arch} }
