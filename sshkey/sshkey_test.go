package sshkey_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/aurimasniekis/go-x/sshkey"
)

func TestGenerate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, comment, wantSuffix string
	}{
		{"with comment", "deploy key", " deploy key"},
		{"no comment", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := sshkey.Generate(tc.comment)
			if err != nil {
				t.Fatal(err)
			}
			signer, err := ssh.ParsePrivateKey(p.PrivatePEM)
			if err != nil {
				t.Fatalf("ParsePrivateKey: %v", err)
			}
			if signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
				t.Errorf("type = %s", signer.PublicKey().Type())
			}
			if !strings.HasPrefix(p.Authorized, "ssh-ed25519 ") || !strings.HasSuffix(p.Authorized, tc.wantSuffix) {
				t.Errorf("Authorized = %q", p.Authorized)
			}
			if tc.wantSuffix == "" && strings.Contains(p.Authorized, "  ") || strings.HasSuffix(p.Authorized, " ") {
				t.Errorf("Authorized has stray spaces: %q", p.Authorized)
			}
			if want := ssh.FingerprintSHA256(signer.PublicKey()); p.Fingerprint != want {
				t.Errorf("Fingerprint = %q, want %q", p.Fingerprint, want)
			}
			got, err := sshkey.Fingerprint(p.Authorized)
			if err != nil || got != p.Fingerprint {
				t.Errorf("Fingerprint(Authorized) = %q, %v", got, err)
			}
			if !bytes.HasPrefix(p.PrivatePEM, []byte("-----BEGIN OPENSSH PRIVATE KEY-----")) {
				t.Errorf("not an OpenSSH PEM")
			}
		})
	}
}

func TestGenerateErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		comment string
		opts    []sshkey.GenerateOption
		want    error
	}{
		{"line break in comment", "a\nb", nil, sshkey.ErrAuthorizedKey},
		{"carriage return in comment", "a\rb", nil, sshkey.ErrAuthorizedKey},
		{"nil entropy", "", []sshkey.GenerateOption{sshkey.WithRand(nil)}, sshkey.ErrInvalidOption},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := sshkey.Generate(tc.comment, tc.opts...); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
	t.Run("entropy failure", func(t *testing.T) {
		t.Parallel()
		if _, err := sshkey.Generate("", sshkey.WithRand(bytes.NewReader(nil))); err == nil {
			t.Error("want an error from an empty entropy source")
		}
	})
}

func TestGenerateWithRand(t *testing.T) {
	t.Parallel()
	seed := bytes.Repeat([]byte{7}, 32)
	a, err := sshkey.Generate("c", sshkey.WithRand(bytes.NewReader(seed)))
	if err != nil {
		t.Fatal(err)
	}
	b, err := sshkey.Generate("c", sshkey.WithRand(bytes.NewReader(seed)))
	if err != nil {
		t.Fatal(err)
	}
	if a.Authorized != b.Authorized || a.Fingerprint != b.Fingerprint {
		t.Errorf("same seed gave different keys: %q vs %q", a.Authorized, b.Authorized)
	}
}

func TestFingerprint(t *testing.T) {
	t.Parallel()
	p, err := sshkey.Generate("x")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		in   string
		ok   bool
	}{
		{"valid", p.Authorized, true},
		{"with options", `from="10.0.0.1" ` + p.Authorized, true},
		{"empty", "", false},
		{"garbage", "not a key", false},
		{"truncated", p.Authorized[:30], false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := sshkey.Fingerprint(tc.in)
			if tc.ok {
				if err != nil || got != p.Fingerprint {
					t.Errorf("= %q, %v; want %q", got, err, p.Fingerprint)
				}
				return
			}
			if !errors.Is(err, sshkey.ErrAuthorizedKey) || got != "" {
				t.Errorf("= %q, %v; want ErrAuthorizedKey", got, err)
			}
		})
	}
}

func TestKnownHostLine(t *testing.T) {
	t.Parallel()
	p, err := sshkey.Generate("")
	if err != nil {
		t.Fatal(err)
	}
	signer, _ := ssh.ParsePrivateKey(p.PrivatePEM)
	tests := []struct {
		name, addr, wantHost string
	}{
		{"bare host", "github.com", "github.com"},
		{"port 22", "github.com:22", "github.com"},
		{"other port", "127.0.0.1:2222", "[127.0.0.1]:2222"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := sshkey.KnownHostLine(tc.addr, signer.PublicKey())
			if strings.ContainsAny(line, "\n") {
				t.Errorf("line has a line break: %q", line)
			}
			keys, err := sshkey.ParseKnownHosts(line, sshkey.Limits{})
			if err != nil || len(keys) != 1 {
				t.Fatalf("ParseKnownHosts = %v, %v", keys, err)
			}
			if len(keys[0].Hosts) != 1 || keys[0].Hosts[0] != tc.wantHost {
				t.Errorf("Hosts = %v, want [%s]", keys[0].Hosts, tc.wantHost)
			}
			if !bytes.Equal(keys[0].Key.Marshal(), signer.PublicKey().Marshal()) {
				t.Error("key differs")
			}
		})
	}
}
