package settings_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/hostexec"
)

func TestProjectKey(t *testing.T) {
	t.Parallel()
	long := "/srv/" + strings.Repeat("a", 300)
	tests := []struct{ name, path, want string }{
		{name: "plain", path: "/srv/work", want: "-srv-work"},
		{name: "dots and spaces", path: "/srv/my app/v1.2_x", want: "-srv-my-app-v1-2-x"},
		{name: "dash kept", path: "/srv/a-b", want: "-srv-a-b"},
		{name: "non-ascii", path: "/srv/café", want: "-srv-caf-"},
		{name: "astral", path: "/srv/😀", want: "-srv---"},
		{name: "root", path: "/", want: "-"},
		{name: "empty", path: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := settings.ProjectKey(tt.path); got != tt.want {
				t.Fatalf("ProjectKey(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
	if got, want := settings.ProjectKey("/srv/"+strings.Repeat("é", 120)+strings.Repeat("😀", 40)+"/x"), "-srv"+strings.Repeat("-", 196)+"-t1glrc"; got != want {
		t.Fatalf("golden long key = %q, want %q", got, want)
	}
	got := settings.ProjectKey(long)
	if !strings.HasPrefix(got, "-srv-"+strings.Repeat("a", 195)+"-") || len(got) <= 201 || len(got) > 201+8 {
		t.Fatalf("long key = %q", got)
	}
	if got != settings.ProjectKey(long) || got == settings.ProjectKey(long+"b") {
		t.Fatalf("long key must be stable and depend on the whole path")
	}
}

func TestProjectRoot(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		git  *string // content of .git; nil means absent
		dir  bool    // make .git a directory
		sub  string  // directory below the checkout to ask about
		want func(dir string) string
	}{
		{name: "no git", want: func(d string) string { return d }},
		{name: "git dir", dir: true, want: func(d string) string { return d }},
		{name: "worktree", git: new("gitdir: /srv/main/.git/worktrees/feat\n"), want: func(string) string { return "/srv/main" }},
		{name: "relative worktree", git: new("gitdir: ../main/.git/worktrees/feat"), want: func(d string) string { return filepath.Join(filepath.Dir(d), "main") }},
		{name: "submodule", git: new("gitdir: /srv/main/.git/modules/sub"), want: func(d string) string { return d }},
		{name: "repo subdirectory", dir: true, sub: "a/b", want: func(d string) string { return d }},
		{name: "worktree subdirectory", git: new("gitdir: /srv/main/.git/worktrees/feat\n"), sub: "pkg", want: func(string) string { return "/srv/main" }},
		{name: "garbage", git: new("hello"), want: func(d string) string { return d }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "wt")
			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			switch {
			case tt.dir:
				if err := os.Mkdir(filepath.Join(dir, ".git"), 0o750); err != nil {
					t.Fatal(err)
				}
			case tt.git != nil:
				if err := os.WriteFile(filepath.Join(dir, ".git"), []byte(*tt.git), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ask := dir
			if tt.sub != "" {
				ask = filepath.Join(dir, tt.sub)
				if err := os.MkdirAll(ask, 0o750); err != nil {
					t.Fatal(err)
				}
			}
			got, err := settings.ProjectRoot(t.Context(), nil, ask)
			if err != nil {
				t.Fatal(err)
			}
			if want := tt.want(dir); got != want {
				t.Fatalf("ProjectRoot = %q, want %q", got, want)
			}
		})
	}
}

func TestProjectRootTransportError(t *testing.T) {
	t.Parallel()
	host, err := hostexec.SSH("agent@example.invalid",
		hostexec.WithSSHBinary(fakeSSH(t, "255", "Host key verification failed.")),
		hostexec.WithoutMultiplexing())
	if err != nil {
		t.Fatal(err)
	}
	got, err := settings.ProjectRoot(t.Context(), host, "/srv/work/sub")
	if err == nil {
		t.Fatalf("ProjectRoot = %q, want an error for a failing host", got)
	}
	if _, ok := errors.AsType[*hostexec.TransportError](err); !ok {
		t.Fatalf("error %v does not wrap *hostexec.TransportError", err)
	}
}

func TestProjectRootCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := settings.ProjectRoot(ctx, nil, t.TempDir()); err == nil {
		t.Fatal("want an error for a canceled context")
	}
}
