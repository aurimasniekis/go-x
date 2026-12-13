package metrics

import (
	"runtime"
	"runtime/debug"
	"testing"
)

func TestBuildInfoFallback(t *testing.T) {
	t.Parallel()
	embedded := &debug.BuildInfo{
		Main:     debug.Module{Version: "v0.9.0"},
		Settings: []debug.BuildSetting{{Key: "vcs.time", Value: "x"}, {Key: "vcs.revision", Value: "deadbeef"}},
	}
	tests := []struct {
		name string
		set  BuildInfo
		read func() (*debug.BuildInfo, bool)
		want BuildInfo
	}{
		{
			name: "embedded",
			read: func() (*debug.BuildInfo, bool) { return embedded, true },
			want: BuildInfo{Version: "v0.9.0", Revision: "deadbeef", GoVersion: runtime.Version()},
		},
		{
			name: "given wins",
			set:  BuildInfo{Version: "v1.0.0", Revision: "cafe", GoVersion: "go1.27.0"},
			read: func() (*debug.BuildInfo, bool) { return embedded, true },
			want: BuildInfo{Version: "v1.0.0", Revision: "cafe", GoVersion: "go1.27.0"},
		},
		{
			name: "partly given",
			set:  BuildInfo{Version: "v1.0.0"},
			read: func() (*debug.BuildInfo, bool) { return embedded, true },
			want: BuildInfo{Version: "v1.0.0", Revision: "deadbeef", GoVersion: runtime.Version()},
		},
		{
			name: "devel",
			read: func() (*debug.BuildInfo, bool) {
				return &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, true
			},
			want: BuildInfo{Version: "dev", Revision: "unknown", GoVersion: runtime.Version()},
		},
		{
			name: "unavailable",
			read: func() (*debug.BuildInfo, bool) { return nil, false },
			want: BuildInfo{Version: "dev", Revision: "unknown", GoVersion: runtime.Version()},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := defaultConfig()
			c.build, c.readBuild = tt.set, tt.read
			if got := c.buildInfo(); got != tt.want {
				t.Errorf("buildInfo() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestPatternRoute(t *testing.T) {
	t.Parallel()
	tests := []struct{ pattern, want string }{
		{"", ""},
		{"/", "/"},
		{"/users/{id}", "/users/{id}"},
		{"GET /users/{id}", "/users/{id}"},
		{"GET  \t/files/{path...}", "/files/{path...}"},
		{"example.com/", "/"},
		{"POST example.com/items/{$}", "/items/{$}"},
		{"GET", ""},
		{"example.com", ""},
	}
	for _, tt := range tests {
		if got := patternRoute(tt.pattern); got != tt.want {
			t.Errorf("patternRoute(%q) = %q, want %q", tt.pattern, got, tt.want)
		}
	}
}

func TestLabelHelpers(t *testing.T) {
	t.Parallel()
	for code, want := range map[int]string{0: Other, 99: Other, 101: "1xx", 204: "2xx", 302: "3xx", 404: "4xx", 503: "5xx", 600: Other} {
		if got := codeClass(code); got != want {
			t.Errorf("codeClass(%d) = %q, want %q", code, got, want)
		}
	}
	for method, want := range map[string]string{"GET": "GET", "PATCH": "PATCH", "get": Other, "PURGE": Other, "": Other} {
		if got := methodLabel(method); got != want {
			t.Errorf("methodLabel(%q) = %q, want %q", method, got, want)
		}
	}
	for name, want := range map[string]bool{"users.create": true, "a": true, "job-1_x": true, "": false, "Users": false, "1a": false, "a b": false, ".a": false} {
		if got := validName(name); got != want {
			t.Errorf("validName(%q) = %v, want %v", name, got, want)
		}
	}
	for _, s := range []string{"other", "x"} {
		if healthStatus(s) != Other || checkStatus(s) != Other {
			t.Errorf("status %q not mapped to Other", s)
		}
	}
}
