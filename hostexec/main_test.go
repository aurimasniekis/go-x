package hostexec_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain doubles as the fake programs the tests need. Each test links
// "ssh", "docker", "podman" and "hxhelper" in its own temporary directory
// to this test binary; run under one of those names, the binary behaves
// as that program instead of running tests.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "ssh":
		os.Exit(fakeSSH())
	case "docker", "podman":
		os.Exit(fakeEngine())
	case "hxhelper":
		os.Exit(helper())
	}
	// Every program the tests start inherits this, so Unset has
	// something to remove on every backend.
	_ = os.Setenv("HX_INHERITED", "inherited")
	// Race-enabled binaries sleep 1s at exit by default; the fakes are
	// this binary, so skip that.
	if gorace := os.Getenv("GORACE"); !strings.Contains(gorace, "atexit_sleep_ms") {
		_ = os.Setenv("GORACE", strings.TrimSpace(gorace+" atexit_sleep_ms=0"))
	}
	os.Exit(m.Run())
}
