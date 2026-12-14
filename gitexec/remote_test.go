package gitexec_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/gitexec"
)

func TestParseRemote(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		raw     string
		local   bool
		want    gitexec.Remote
		wantErr bool
	}{
		{"https", "https://github.com/o/r.git", false, gitexec.Remote{Scheme: "https", Host: "github.com", Path: "/o/r.git"}, false},
		{"https with port", "https://example.com:8443/r", false, gitexec.Remote{Scheme: "https", Host: "example.com", Port: "8443", Path: "/r"}, false},
		{"ssh url with user", "ssh://git@example.com:2222/o/r.git", false, gitexec.Remote{Scheme: "ssh", User: "git", Host: "example.com", Port: "2222", Path: "/o/r.git"}, false},
		{"scp", "git@github.com:o/r.git", false, gitexec.Remote{Scheme: "scp", User: "git", Host: "github.com", Path: "o/r.git"}, false},
		{"scp without user", "example.com:r.git", false, gitexec.Remote{Scheme: "scp", Host: "example.com", Path: "r.git"}, false},
		{"scp ipv6", "git@[::1]:r.git", false, gitexec.Remote{Scheme: "scp", User: "git", Host: "::1", Path: "r.git"}, false},
		{"local path allowed", "/srv/repo", true, gitexec.Remote{Path: "/srv/repo"}, false},
		{"file allowed", "file:///srv/repo", true, gitexec.Remote{Scheme: "file", Path: "/srv/repo"}, false},
		{"http allowed", "http://example.com/r", true, gitexec.Remote{Scheme: "http", Host: "example.com", Path: "/r"}, false},
		{"empty", "", false, gitexec.Remote{}, true},
		{"local path refused", "/srv/repo", false, gitexec.Remote{}, true},
		{"file refused", "file:///srv/repo", false, gitexec.Remote{}, true},
		{"http refused", "http://example.com/r", false, gitexec.Remote{}, true},
		{"git refused", "git://example.com/r", false, gitexec.Remote{}, true},
		{"https credentials", "https://user:pw@example.com/r", true, gitexec.Remote{}, true},
		{"https user only", "https://token@example.com/r", true, gitexec.Remote{}, true},
		{"ssh password", "ssh://git:pw@example.com/r", false, gitexec.Remote{}, true},
		{"ext helper", "ext::sh -c id", false, gitexec.Remote{}, true},
		{"fd helper", "fd::3", true, gitexec.Remote{}, true},
		{"option", "-oProxyCommand=x", false, gitexec.Remote{}, true},
		{"option host url", "ssh://-oProxyCommand=x/r", false, gitexec.Remote{}, true},
		{"option host scp", "git@-oFoo:r", false, gitexec.Remote{}, true},
		{"whitespace", "https://example.com/a b", false, gitexec.Remote{}, true},
		{"control char", "https://example.com/a\x01", false, gitexec.Remote{}, true},
		{"query", "https://example.com/r?token=1", false, gitexec.Remote{}, true},
		{"fragment", "https://example.com/r#x", false, gitexec.Remote{}, true},
		{"no host", "https:///r", false, gitexec.Remote{}, true},
		{"unknown scheme", "ftp://example.com/r", false, gitexec.Remote{}, true},
		{"relative path", "some/dir", true, gitexec.Remote{}, true},
		{"too long", "https://example.com/" + string(make([]byte, 2000)), false, gitexec.Remote{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var opts []gitexec.RemoteOption
			if tt.local {
				opts = append(opts, gitexec.AllowLocal())
			}
			got, err := gitexec.ParseRemote(tt.raw, opts...)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseRemote(%q) error = %v, wantErr %v", tt.raw, err, tt.wantErr)
			}
			if err != nil {
				if !errors.Is(err, gitexec.ErrInvalidRemote) {
					t.Errorf("error %v does not match ErrInvalidRemote", err)
				}
				return
			}
			_ = got.String()
			if got.Scheme != tt.want.Scheme || got.User != tt.want.User || got.Host != tt.want.Host || got.Port != tt.want.Port || got.Path != tt.want.Path {
				t.Errorf("ParseRemote(%q) = %+v, want %+v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestParseRemoteErrorDoesNotLeak(t *testing.T) {
	t.Parallel()
	_, err := gitexec.ParseRemote("https://user:hunter2@example.com/r")
	if err == nil || len(err.Error()) > 80 {
		t.Fatalf("error = %v", err)
	}
	for _, leak := range []string{"hunter2", "user", "example.com"} {
		if contains(err.Error(), leak) {
			t.Errorf("error leaks %q: %v", leak, err)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestRedactURL(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, want string }{
		{"password", "https://user:pw@example.com/r.git", "https://example.com/r.git"},
		{"token user", "https://token@example.com/r.git", "https://example.com/r.git"},
		{"ssh user kept", "ssh://git@example.com/r.git", "ssh://git@example.com/r.git"},
		{"ssh password removed", "ssh://git:pw@example.com/r.git", "ssh://example.com/r.git"},
		{"query and fragment", "https://example.com/r?token=abc#frag", "https://example.com/r"},
		{"nothing to hide", "https://example.com/r.git", "https://example.com/r.git"},
		{"scp with password", "user:pw@example.com:o/r.git", "example.com:o/r.git"},
		{"scp unchanged", "git@github.com:o/r.git", "git@github.com:o/r.git"},
		{"not a url", "just text", "just text"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := gitexec.RedactURL(tt.in); got != tt.want {
				t.Errorf("RedactURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestIsSSHAndRemoteMethods(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw  string
		want bool
	}{
		{"git@github.com:o/r.git", true},
		{"example.com:r", true},
		{"ssh://git@example.com/r", true},
		{"SSH://example.com/r", true},
		{"git+ssh://example.com/r", true},
		{"ssh+git://example.com/r", true},
		{"https://example.com/r", false},
		{"file:///x", false},
		{"/abs/path", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := gitexec.IsSSH(tt.raw); got != tt.want {
			t.Errorf("IsSSH(%q) = %v, want %v", tt.raw, got, tt.want)
		}
	}
	r, err := gitexec.ParseRemote("ssh://git@example.com/r.git")
	if err != nil || !r.SSH() || r.String() != "ssh://git@example.com/r.git" {
		t.Errorf("Remote = %+v, %v", r, err)
	}
}

func TestValidBranch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want bool
	}{
		{"main", true},
		{"feat/new-thing", true},
		{"v1.2.3", true},
		{"a_b", true},
		{"", false},
		{"-x", false},
		{"/x", false},
		{"a..b", false},
		{"a//b", false},
		{"a/", false},
		{"x.", false},
		{"x.lock", false},
		{"a/b.lock", false},
		{"a/.hidden", false},
		{".x", false},
		{"a b", false},
		{"a:b", false},
		{"a~1", false},
		{"a@{1}", false},
		{"é", false},
	}
	for _, tt := range tests {
		if got := gitexec.ValidBranch(tt.in); got != tt.want {
			t.Errorf("ValidBranch(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
	if gitexec.ValidBranch(strings.Repeat("a", 101)) {
		t.Error("101-character branch accepted")
	}
}

func TestValidRelPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want bool
	}{
		{"a", true},
		{"a/b/c.txt", true},
		{"dir.d/file", true},
		{"", false},
		{".", false},
		{"..", false},
		{"../x", false},
		{"a/../b", false},
		{"/abs", false},
		{"a//b", false},
		{"a/./b", false},
		{"a/", false},
		{".git", false},
		{"a/.GIT/x", false},
		{"-flag", false},
		{"a/-b", false},
		{"a\\b", false},
		{"a\x00b", false},
		{"a\nb", false},
	}
	for _, tt := range tests {
		if got := gitexec.ValidRelPath(tt.in); got != tt.want {
			t.Errorf("ValidRelPath(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
