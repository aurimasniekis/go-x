package agentsock_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/aurimasniekis/go-x/sshkey"
	"github.com/aurimasniekis/go-x/sshkey/agentsock"
	"github.com/aurimasniekis/go-x/sshkey/sshtest"
)

func hostKeys(t *testing.T) []sshkey.HostKey {
	t.Helper()
	_, hs := sshtest.NewKey(t)
	keys, err := sshkey.ParseKnownHosts(sshkey.KnownHostLine("git.example:2222", hs.PublicKey()), sshkey.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func client(t *testing.T, a *agentsock.Agent) agent.ExtendedAgent {
	t.Helper()
	c, err := (&net.Dialer{}).DialContext(t.Context(), "unix", a.Socket())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return agent.NewClient(c)
}

func TestSignOverSocket(t *testing.T) {
	t.Parallel()
	_, signer := sshtest.NewKey(t)
	a, err := agentsock.Serve(t.Context(), signer, hostKeys(t), agentsock.WithDir(t.TempDir()), agentsock.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	c := client(t, a)

	keys, err := c.List()
	if err != nil || len(keys) != 1 || !bytes.Equal(keys[0].Blob, signer.PublicKey().Marshal()) {
		t.Fatalf("List = %v, %v", keys, err)
	}
	data := []byte("challenge")
	sig, err := c.Sign(signer.PublicKey(), data)
	if err != nil {
		t.Fatal(err)
	}
	if err := signer.PublicKey().Verify(data, sig); err != nil {
		t.Errorf("signature does not verify: %v", err)
	}
	sig, err = c.SignWithFlags(signer.PublicKey(), data, agent.SignatureFlagRsaSha256)
	if err != nil {
		t.Fatal(err)
	}
	if err := signer.PublicKey().Verify(data, sig); err != nil {
		t.Errorf("flagged signature does not verify: %v", err)
	}
	_, otherSigner := sshtest.NewKey(t)
	if _, err := c.Sign(otherSigner.PublicKey(), data); err == nil {
		t.Error("signed with a key the agent does not hold")
	}
}

func TestSigningOnly(t *testing.T) {
	t.Parallel()
	_, signer := sshtest.NewKey(t)
	a, err := agentsock.Serve(t.Context(), signer, hostKeys(t), agentsock.WithDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	c := client(t, a)
	pem, _ := sshtest.NewKey(t)
	raw, err := ssh.ParseRawPrivateKey(pem)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		do   func() error
	}{
		{"add", func() error { return c.Add(agent.AddedKey{PrivateKey: raw}) }},
		{"remove", func() error { return c.Remove(signer.PublicKey()) }},
		{"remove all", c.RemoveAll},
		{"lock", func() error { return c.Lock([]byte("pw")) }},
		{"unlock", func() error { return c.Unlock([]byte("pw")) }},
		{"extension", func() error { _, err := c.Extension("x@example", nil); return err }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := tc.do(); err == nil {
				t.Error("request succeeded; want refusal")
			}
		})
	}
	keys, err := c.List()
	if err != nil || len(keys) != 1 {
		t.Errorf("agent changed: %v, %v", keys, err)
	}
}

func TestServeErrors(t *testing.T) {
	t.Parallel()
	_, signer := sshtest.NewKey(t)
	tests := []struct {
		name   string
		signer ssh.Signer
		keys   []sshkey.HostKey
		opts   []agentsock.Option
		want   error
	}{
		{"nil signer", nil, hostKeys(t), nil, agentsock.ErrNoSigner},
		{"no host keys", signer, nil, nil, agentsock.ErrNoHostKeys},
		{"zero host key", signer, []sshkey.HostKey{{}}, nil, agentsock.ErrNoHostKeys},
		{"empty dir option", signer, hostKeys(t), []agentsock.Option{agentsock.WithDir("")}, agentsock.ErrInvalidOption},
		{"nil logger option", signer, hostKeys(t), []agentsock.Option{agentsock.WithLogger(nil)}, agentsock.ErrInvalidOption},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, err := agentsock.Serve(t.Context(), tc.signer, tc.keys, tc.opts...)
			if !errors.Is(err, tc.want) || a != nil {
				t.Errorf("= %v, %v; want %v", a, err, tc.want)
			}
		})
	}
	t.Run("missing directory", func(t *testing.T) {
		t.Parallel()
		_, err := agentsock.Serve(t.Context(), signer, hostKeys(t), agentsock.WithDir(filepath.Join(t.TempDir(), "nope")))
		if err == nil {
			t.Error("want an error")
		}
	})
}

func TestEnvAndFolder(t *testing.T) {
	t.Parallel()
	_, signer := sshtest.NewKey(t)
	parent := t.TempDir()
	keys := hostKeys(t)
	a, err := agentsock.Serve(t.Context(), signer, keys, agentsock.WithDir(parent))
	if err != nil {
		t.Fatal(err)
	}
	env := a.Env()
	if len(env) != 2 || env[0] != "GIT_SSH_VARIANT=ssh" || !strings.HasPrefix(env[1], "GIT_SSH_COMMAND=ssh -F /dev/null ") {
		t.Fatalf("Env = %v", env)
	}
	for _, want := range []string{`'IdentityAgent="` + a.Socket() + `"'`, "StrictHostKeyChecking=yes", "BatchMode=yes", "GlobalKnownHostsFile=/dev/null", "PasswordAuthentication=no"} {
		if !strings.Contains(env[1], want) {
			t.Errorf("GIT_SSH_COMMAND lacks %q: %s", want, env[1])
		}
	}
	env[0] = "changed"
	if a.Env()[0] != "GIT_SSH_VARIANT=ssh" {
		t.Error("Env returned shared storage")
	}
	dir := filepath.Dir(a.Socket())
	if filepath.Dir(dir) != parent {
		t.Errorf("folder %s not under %s", dir, parent)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("folder mode = %v, %v", fi, err)
	}
	kh, err := os.ReadFile(filepath.Join(dir, "known_hosts"))
	if err != nil || strings.TrimSpace(string(kh)) != keys[0].Line() {
		t.Errorf("known_hosts = %q, %v", kh, err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("folder still there: %v", err)
	}
	if _, err := (&net.Dialer{}).DialContext(t.Context(), "unix", a.Socket()); err == nil {
		t.Error("socket still accepts connections")
	}
}

func TestCloseCutsClients(t *testing.T) {
	t.Parallel()
	_, signer := sshtest.NewKey(t)
	a, err := agentsock.Serve(t.Context(), signer, hostKeys(t), agentsock.WithDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	c := client(t, a)
	if _, err := c.List(); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	if _, err := c.List(); err == nil {
		t.Error("List worked after Close")
	}
}

func TestContextCancelCloses(t *testing.T) {
	t.Parallel()
	_, signer := sshtest.NewKey(t)
	ctx, cancel := context.WithCancel(t.Context())
	a, err := agentsock.Serve(ctx, signer, hostKeys(t), agentsock.WithDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	_ = a.Close() // waits for the cancellation's own Close to finish too
	if _, err := os.Stat(filepath.Dir(a.Socket())); !os.IsNotExist(err) {
		t.Errorf("folder still there: %v", err)
	}
}

func TestNilAgentClose(t *testing.T) {
	t.Parallel()
	var a *agentsock.Agent
	if err := a.Close(); err != nil {
		t.Error(err)
	}
}

func TestServeCanceledContext(t *testing.T) {
	t.Parallel()
	_, signer := sshtest.NewKey(t)
	keys := hostKeys(t)
	for range 20 {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		a, err := agentsock.Serve(ctx, signer, keys, agentsock.WithDir(t.TempDir()))
		if err != nil {
			continue // listening on a canceled context may fail; that is fine
		}
		_ = a.Close()
	}
}

func TestSignRSADefaultsToSHA2(t *testing.T) {
	t.Parallel()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	a, err := agentsock.Serve(t.Context(), signer, hostKeys(t), agentsock.WithDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	c := client(t, a)
	for name, flags := range map[string]agent.SignatureFlags{"none": 0, "sha256": agent.SignatureFlagRsaSha256, "sha512": agent.SignatureFlagRsaSha512} {
		sig, err := c.SignWithFlags(signer.PublicKey(), []byte("x"), flags)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := ssh.KeyAlgoRSASHA256
		if flags == agent.SignatureFlagRsaSha512 {
			want = ssh.KeyAlgoRSASHA512
		}
		if sig.Format != want {
			t.Errorf("%s: format = %q, want %q", name, sig.Format, want)
		}
	}
}

// TestEnvThroughSSH feeds GIT_SSH_COMMAND to a shell and asks ssh for its
// effective configuration, for folders ssh or the shell could misread.
func TestEnvThroughSSH(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh not installed")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
	for name, sub := range map[string]string{
		"plain":        "plain",
		"space":        "sp ace",
		"single quote": "it's",
		"double quote": `say "hi"`,
		"percent":      "50%h",
		"backslash":    `a\b`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := filepath.Join(t.TempDir(), sub)
			if err := os.MkdirAll(base, 0o700); err != nil {
				t.Skipf("folder name not supported: %v", err)
			}
			_, signer := sshtest.NewKey(t)
			a, err := agentsock.Serve(t.Context(), signer, hostKeys(t), agentsock.WithDir(base))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Close() })
			var cmdline string
			for _, e := range a.Env() {
				if v, ok := strings.CutPrefix(e, "GIT_SSH_COMMAND="); ok {
					cmdline = v
				}
			}
			cmd := exec.CommandContext( //nolint:gosec // test runs the env this module built, to see how ssh parses it
				t.Context(), "sh", "-c", cmdline+" -G example.test")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("ssh -G: %v\n%s", err, out)
			}
			cfg := map[string][]string{}
			for l := range strings.SplitSeq(string(out), "\n") {
				k, v, _ := strings.Cut(l, " ")
				cfg[k] = append(cfg[k], v)
			}
			if got := cfg["identityagent"]; len(got) != 1 || got[0] != a.Socket() {
				t.Errorf("identityagent = %q, want %q", got, a.Socket())
			}
			if got := cfg["userknownhostsfile"]; len(got) != 1 || filepath.Dir(got[0]) != filepath.Dir(a.Socket()) {
				t.Errorf("userknownhostsfile = %q, want a file next to the socket", got)
			}
			// Only the placeholder under the agent folder; none of ~/.ssh/id_*.
			// ssh -G prints the identity file before expanding percent tokens.
			if got := cfg["identityfile"]; len(got) != 1 || filepath.Dir(strings.ReplaceAll(got[0], "%%", "%")) != filepath.Dir(a.Socket()) {
				t.Errorf("identityfile = %q, want only a path in the agent folder", got)
			}
		})
	}
}
