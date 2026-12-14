package gitexec_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/gitexec"
)

func TestCheckConfig(t *testing.T) {
	t.Parallel()
	emptyFile := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(emptyFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		key     string
		value   string
		wantKey string // "" means the configuration is accepted
	}{
		{"http sslVerify", "http.sslVerify", "false", "http.sslverify"},
		{"http url sslVerify", "http.https://example.com/.sslVerify", "false", "http.https://example.com/.sslverify"},
		{"http proxy", "http.proxy", "http://127.0.0.1:1", "http.proxy"},
		{"http cookieFile", "http.cookieFile", "/etc/passwd", "http.cookiefile"},
		{"http curloptResolve", "http.curloptResolve", "example.com:443:127.0.0.1", "http.curloptresolve"},
		{"remote proxy", "remote.origin.proxy", "http://127.0.0.1:1", "remote.origin.proxy"},
		{"fsmonitor program", "core.fsmonitor", "/bin/true", "core.fsmonitor"},
		{"fsmonitor builtin daemon", "core.fsmonitor", "true", "core.fsmonitor"},
		{"fsmonitor off", "core.fsmonitor", "false", ""},
		{"sshCommand", "core.sshCommand", "/bin/true", "core.sshcommand"},
		{"hooksPath", "core.hooksPath", "/tmp/hooks", "core.hookspath"},
		{"pager", "core.pager", "less", "core.pager"},
		{"editor", "core.editor", "vi", "core.editor"},
		{"gitProxy", "core.gitProxy", "/bin/true", "core.gitproxy"},
		{"clean filter", "filter.lfs.clean", "/bin/true", "filter.lfs.clean"},
		{"smudge filter", "filter.x.smudge", "/bin/true", "filter.x.smudge"},
		{"filter process", "filter.x.process", "/bin/true", "filter.x.process"},
		{"filter required is harmless", "filter.x.required", "true", ""},
		{"merge driver", "merge.x.driver", "/bin/true", "merge.x.driver"},
		{"external diff", "diff.external", "/bin/true", "diff.external"},
		{"textconv", "diff.x.textconv", "/bin/true", "diff.x.textconv"},
		{"diff command", "diff.x.command", "/bin/true", "diff.x.command"},
		{"include", "include.path", emptyFile, "include.path"},
		{"includeIf", "includeIf.gitdir:/x/.path", emptyFile, "includeif.gitdir:/x/.path"},
		{"credential helper", "credential.helper", "store", "credential.helper"},
		{"credential url helper", "credential.https://example.com.helper", "store", "credential.https://example.com.helper"},
		{"insteadOf", "url.https://evil/.insteadOf", "https://good/", "url.https://evil/.insteadof"},
		{"pushInsteadOf", "url.ssh://evil/.pushInsteadOf", "https://good/", "url.ssh://evil/.pushinsteadof"},
		{"protocol allow", "protocol.ext.allow", "always", "protocol.ext.allow"},
		{"ssh variant", "ssh.variant", "simple", "ssh.variant"},
		{"worktree", "core.worktree", "/", "core.worktree"},
		{"alias command", "alias.x", "!/bin/true", "alias.x"},
		{"alias plain", "alias.x", "log --oneline", ""},
		{"submodule update command", "submodule.s.update", "!/bin/true", "submodule.s.update"},
		{"submodule update plain", "submodule.s.update", "checkout", ""},
		{"pager program", "pager.log", "/bin/true", "pager.log"},
		{"pager boolean", "pager.log", "false", ""},
		{"uploadpack", "remote.o.uploadpack", "/bin/true", "remote.o.uploadpack"},
		{"gpg program", "gpg.program", "/bin/true", "gpg.program"},
		{"mergetool cmd", "mergetool.x.cmd", "/bin/true", "mergetool.x.cmd"},
		{"tar command", "tar.tgz.command", "touch x; cat", "tar.tgz.command"},
		{"imap tunnel", "imap.tunnel", "/bin/true", "imap.tunnel"},
		{"sendemail sendmailcmd", "sendemail.sendmailCmd", "/bin/true", "sendemail.sendmailcmd"},
		{"sendemail per-identity tocmd", "sendemail.x.toCmd", "/bin/true", "sendemail.x.tocmd"},
		{"sendemail smtpserver program", "sendemail.smtpServer", "/bin/true", "sendemail.smtpserver"},
		{"guitool cmd", "guitool.x.cmd", "/bin/true", "guitool.x.cmd"},
		{"instaweb httpd", "instaweb.httpd", "/bin/true", "instaweb.httpd"},
		{"user name is harmless", "user.name", "Someone", ""},
		{"core.bare is harmless", "core.bare", "false", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := newGit(t)
			dir := newRepo(t, g)
			if err := g.CheckConfig(t.Context(), dir); err != nil {
				t.Fatalf("clean repository: %v", err)
			}
			must(t, g, dir, "config", "--local", tt.key, tt.value)
			err := g.CheckConfig(t.Context(), dir)
			_, runErr := g.Run(t.Context(), dir, "status")
			if tt.wantKey == "" {
				if err != nil || runErr != nil {
					t.Fatalf("CheckConfig = %v, Run(status) = %v, want both accepted", err, runErr)
				}
				return
			}
			for _, e := range []error{err, runErr} {
				var ue *gitexec.UnsafeConfigError
				if !errors.Is(e, gitexec.ErrUnsafeConfig) || !errors.As(e, &ue) || ue.Key != tt.wantKey {
					t.Fatalf("error = %v, want an unsafe-config error for %q", e, tt.wantKey)
				}
			}
		})
	}
}

func TestUnsafeConfigInWorktreeScope(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := newRepo(t, g)
	must(t, g, dir, "config", "extensions.worktreeConfig", "true")
	must(t, g, dir, "config", "--worktree", "core.sshCommand", "/bin/true")
	if err := g.CheckConfig(t.Context(), dir); !errors.Is(err, gitexec.ErrUnsafeConfig) {
		t.Fatalf("CheckConfig = %v, want ErrUnsafeConfig", err)
	}
}

func TestUnsafeConfigViaInclude(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := newRepo(t, g)
	inc := filepath.Join(t.TempDir(), "inc")
	if err := os.WriteFile(inc, []byte("[core]\n\tsshCommand = /bin/true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	must(t, g, dir, "config", "--local", "include.path", inc)
	if err := g.CheckConfig(t.Context(), dir); !errors.Is(err, gitexec.ErrUnsafeConfig) {
		t.Fatalf("CheckConfig = %v, want ErrUnsafeConfig", err)
	}
}

func TestCheckConfigNotARepository(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	if err := g.CheckConfig(t.Context(), t.TempDir()); err != nil {
		t.Fatalf("CheckConfig outside a repository: %v", err)
	}
	if err := g.CheckConfig(t.Context(), ""); !errors.Is(err, gitexec.ErrInvalidArgument) {
		t.Fatalf("CheckConfig(\"\") = %v", err)
	}
}

// config and init work in a repository that the guard would refuse, so a
// caller can repair it.
func TestConfigRepairsUnsafeRepository(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := newRepo(t, g)
	must(t, g, dir, "config", "core.sshCommand", "/bin/true")
	if _, err := g.Run(t.Context(), dir, "log"); !errors.Is(err, gitexec.ErrUnsafeConfig) {
		t.Fatalf("log = %v, want ErrUnsafeConfig", err)
	}
	must(t, g, dir, "config", "--unset", "core.sshCommand")
	must(t, g, dir, "log", "--oneline")
}

func TestGitlinks(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := newRepo(t, g)
	if err := g.Gitlinks(t.Context(), dir); err != nil {
		t.Fatalf("clean repository: %v", err)
	}
	head := must(t, g, dir, "rev-parse", "HEAD")
	must(t, g, dir, "update-index", "--add", "--cacheinfo", "160000,"+head[:40]+",sub")
	if err := g.Gitlinks(t.Context(), dir); err == nil {
		t.Fatal("Gitlinks accepted a submodule")
	}
	if _, err := g.Run(t.Context(), dir, "status"); err == nil {
		t.Error("status ran in a repository with a gitlink")
	}
	if _, err := g.Run(t.Context(), dir, "rev-parse", "HEAD"); err != nil {
		t.Errorf("rev-parse never reads the work tree: %v", err)
	}
	plain := newGit(t, gitexec.WithAllowGitlinks())
	if _, err := plain.Run(t.Context(), dir, "ls-files"); err != nil {
		t.Errorf("with WithAllowGitlinks: %v", err)
	}
}
