package sshtest_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/aurimasniekis/go-x/sshkey"
	"github.com/aurimasniekis/go-x/sshkey/agentsock"
	"github.com/aurimasniekis/go-x/sshkey/sshtest"
)

// need skips the test when a binary the scenario runs is not installed.
func need(t *testing.T, bins ...string) {
	t.Helper()
	for _, b := range bins {
		if _, err := exec.LookPath(b); err != nil {
			t.Skipf("%s not installed", b)
		}
	}
}

// git runs git in dir with a clean configuration and returns its combined output.
func git(t *testing.T, dir string, extraEnv []string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// gitFail is git expected to fail; it returns the combined output.
func gitFail(t *testing.T, dir string, extraEnv []string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0"), extraEnv...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("git %s succeeded; want failure\n%s", strings.Join(args, " "), out)
	}
	return string(out)
}

// bareRepo returns a bare repository holding one commit on main.
func bareRepo(t *testing.T, parent string) string {
	t.Helper()
	bare := filepath.Join(parent, "repo.git")
	work := t.TempDir()
	git(t, parent, nil, "init", "-q", "--bare", "-b", "main", bare)
	git(t, work, nil, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "hello.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, work, nil, "add", ".")
	git(t, work, nil, "commit", "-q", "-m", "first")
	git(t, work, nil, "push", "-q", bare, "main")
	return bare
}

// session starts an agent for signer pinned to knownHost.
func session(t *testing.T, signer ssh.Signer, knownHost string) []string {
	t.Helper()
	keys, err := sshkey.ParseKnownHosts(knownHost, sshkey.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := agentsock.Serve(t.Context(), signer, keys, agentsock.WithDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a.Env()
}

func allowOnly(k ssh.PublicKey) func(ssh.PublicKey) bool {
	return func(c ssh.PublicKey) bool { return bytes.Equal(c.Marshal(), k.Marshal()) }
}

func TestClone(t *testing.T) {
	t.Parallel()
	need(t, "git", "ssh")
	root := t.TempDir()
	bare := bareRepo(t, root)
	_, signer := sshtest.NewKey(t)
	addr, known := sshtest.GitServer(t, allowOnly(signer.PublicKey()))
	env := session(t, signer, known)

	dest := filepath.Join(t.TempDir(), "clone")
	git(t, root, env, "clone", "-q", "ssh://git@"+addr+bare, dest)
	if b, err := os.ReadFile(filepath.Join(dest, "hello.txt")); err != nil || string(b) != "hello\n" {
		t.Errorf("cloned file = %q, %v", b, err)
	}
	// Without AllowPush a push is refused.
	out := gitFail(t, dest, env, "push", "origin", "HEAD:refs/heads/other")
	if strings.Contains(out, "refs/heads/other") && strings.Contains(out, "->") {
		t.Errorf("push succeeded: %s", out)
	}
}

func TestPush(t *testing.T) {
	t.Parallel()
	need(t, "git", "ssh")
	root := t.TempDir()
	bare := bareRepo(t, root)
	_, signer := sshtest.NewKey(t)
	addr, known := sshtest.GitServer(t, allowOnly(signer.PublicKey()), sshtest.AllowPush(), sshtest.Root(root))
	env := session(t, signer, known)

	dest := filepath.Join(t.TempDir(), "clone")
	git(t, root, env, "clone", "-q", "ssh://git@"+addr+bare, dest)
	git(t, dest, nil, "commit", "-q", "--allow-empty", "-m", "second")
	git(t, dest, env, "push", "-q", "origin", "HEAD:main")
	if log := git(t, bare, nil, "log", "--format=%s", "main"); !strings.HasPrefix(log, "second") {
		t.Errorf("bare log = %q", log)
	}
}

func TestRoot(t *testing.T) {
	t.Parallel()
	need(t, "git", "ssh")
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	inside := bareRepo(t, root)
	outside := bareRepo(t, parent)
	if err := os.Symlink(outside, filepath.Join(root, "link.git")); err != nil {
		t.Fatal(err)
	}
	_, signer := sshtest.NewKey(t)
	addr, known := sshtest.GitServer(t, allowOnly(signer.PublicKey()), sshtest.Root(root))
	env := session(t, signer, known)

	tests := []struct {
		name, path string
		ok         bool
	}{
		{"absolute inside", inside, true},
		{"root-relative", "/repo.git", true},
		{"absolute outside", outside, false},
		{"dot dot cannot climb out", "/../repo.git", true},
		{"symlink out of root", "link.git", false},
		{"missing", "nope.git", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dest := filepath.Join(t.TempDir(), "clone")
			url := "ssh://git@" + addr + "/" + strings.TrimPrefix(tc.path, "/")
			if filepath.IsAbs(tc.path) {
				url = "ssh://git@" + addr + tc.path
			}
			if tc.ok {
				git(t, root, env, "clone", "-q", url, dest)
				return
			}
			out := gitFail(t, root, env, "clone", "-q", url, dest)
			if _, err := os.Stat(filepath.Join(dest, "hello.txt")); err == nil {
				t.Errorf("escaped the root: %s", out)
			}
		})
	}
}

func TestRootMessage(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	_, signer := sshtest.NewKey(t)
	addr, known := sshtest.GitServer(t, allowOnly(signer.PublicKey()), sshtest.Root(root))
	stderr, status := exec1(t, addr, known, signer, "git-upload-pack '/etc'")
	if status != 128 || !strings.Contains(stderr, "outside the server root") {
		t.Errorf("status = %d, stderr = %q", status, stderr)
	}
}

func TestAuth(t *testing.T) {
	t.Parallel()
	_, good := sshtest.NewKey(t)
	_, bad := sshtest.NewKey(t)
	tests := []struct {
		name  string
		allow func(ssh.PublicKey) bool
		ok    bool
	}{
		{"allowed", allowOnly(good.PublicKey()), true},
		{"other key", allowOnly(bad.PublicKey()), false},
		{"nil allow", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr, known := sshtest.GitServer(t, tc.allow)
			keys, err := sshkey.ParseKnownHosts(known, sshkey.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			cfg := &ssh.ClientConfig{User: "git", Auth: []ssh.AuthMethod{ssh.PublicKeys(good)}, HostKeyCallback: ssh.FixedHostKey(keys[0].Key)}
			c, err := ssh.Dial("tcp", addr, cfg)
			if (err == nil) != tc.ok {
				t.Fatalf("Dial err = %v, want ok=%v", err, tc.ok)
			}
			if c != nil {
				_ = c.Close()
			}
		})
	}
}

func TestExecRefusals(t *testing.T) {
	t.Parallel()
	_, signer := sshtest.NewKey(t)
	addr, known := sshtest.GitServer(t, allowOnly(signer.PublicKey()))
	for _, cmd := range []string{"ls", "git-receive-pack '/tmp/x'", ""} {
		t.Run("cmd "+cmd, func(t *testing.T) {
			t.Parallel()
			if _, status := exec1(t, addr, known, signer, cmd); status != -1 {
				t.Errorf("status = %d, want the request refused", status)
			}
		})
	}
}

// exec1 runs one exec request and returns the stderr and exit status; the
// status is -1 when the server refuses the request.
func exec1(t *testing.T, addr, known string, signer ssh.Signer, command string) (stderr string, status int) {
	t.Helper()
	keys, err := sshkey.ParseKnownHosts(known, sshkey.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{User: "git", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: ssh.FixedHostKey(keys[0].Key)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var eb bytes.Buffer
	s.Stderr = &eb
	err = s.Run(command)
	var ee *ssh.ExitError
	switch {
	case err == nil:
		return eb.String(), 0
	case errors.As(err, &ee):
		return eb.String(), ee.ExitStatus()
	default:
		return eb.String(), -1
	}
}

func TestOptionLikePathRefused(t *testing.T) {
	t.Parallel()
	_, signer := sshtest.NewKey(t)
	addr, known := sshtest.GitServer(t, allowOnly(signer.PublicKey()))
	stderr, status := exec1(t, addr, known, signer, "git-upload-pack '--help'")
	if status != 128 || !strings.Contains(stderr, "option") {
		t.Errorf("status = %d, stderr = %q; want 128 and an option message", status, stderr)
	}
}

func TestRelativeRoot(t *testing.T) {
	t.Parallel()
	need(t, "git", "ssh")
	root := t.TempDir()
	inside := bareRepo(t, root)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, root)
	if err != nil {
		t.Skipf("no relative path to the temp folder: %v", err)
	}
	_, signer := sshtest.NewKey(t)
	addr, known := sshtest.GitServer(t, allowOnly(signer.PublicKey()), sshtest.Root(rel))
	env := session(t, signer, known)
	for _, path := range []string{"/repo.git", inside} {
		git(t, root, env, "clone", "-q", "ssh://git@"+addr+path, filepath.Join(t.TempDir(), "clone"))
	}
}

func TestNewKey(t *testing.T) {
	t.Parallel()
	pem, signer := sshtest.NewKey(t)
	parsed, err := ssh.ParsePrivateKey(pem)
	if err != nil || !bytes.Equal(parsed.PublicKey().Marshal(), signer.PublicKey().Marshal()) {
		t.Errorf("PEM and signer differ: %v", err)
	}
}
