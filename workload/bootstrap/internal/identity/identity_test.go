package identity_test

import (
	"runtime/debug"
	"testing"

	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/identity"
)

func TestVersion(t *testing.T) {
	t.Parallel()
	module := func(path, version string) debug.Module { return debug.Module{Path: path, Version: version} }
	dep := func(m debug.Module) []*debug.Module {
		other := module("example.com/other", "v9.9.9")
		return []*debug.Module{&other, &m}
	}
	replaced := module(identity.ModulePath, "v0.1.0")
	replaced.Replace = &debug.Module{Path: "../bootstrap"}

	tests := map[string]struct {
		info *debug.BuildInfo
		want string
	}{
		"no information":   {nil, identity.Devel},
		"main module":      {&debug.BuildInfo{Main: module(identity.ModulePath, "v0.2.0")}, "v0.2.0"},
		"dependency":       {&debug.BuildInfo{Main: module("example.com/app", "(devel)"), Deps: dep(module(identity.ModulePath, "v0.1.0"))}, "v0.1.0"},
		"replaced":         {&debug.BuildInfo{Deps: dep(replaced)}, identity.Devel},
		"without version":  {&debug.BuildInfo{Deps: dep(module(identity.ModulePath, ""))}, identity.Devel},
		"not in the build": {&debug.BuildInfo{Main: module("example.com/app", "v1.0.0")}, identity.Devel},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := identity.Version(tt.info); got != tt.want {
				t.Errorf("Version = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMarker(t *testing.T) {
	t.Parallel()
	if want := identity.MarkerPrefix + identity.ProtocolText() + ">"; identity.Marker != want {
		t.Errorf("Marker = %q, want %q", identity.Marker, want)
	}
}
