package bootstrap_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/build"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/manifest"
)

// buildDir is where the binaries of this test run are, made by TestMain and
// filled by the first test that needs them.
var buildDir string

var buildOnce = sync.OnceValue(func() error {
	return build.Run(contextForBuild(), build.Options{Out: buildDir})
})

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
