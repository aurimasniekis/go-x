package settings_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/hostexec"
)

// fakeSSH writes an executable stand-in for the ssh client that prints
// stderr and exits with code, so no network or real SSH is involved.
func fakeSSH(t *testing.T, code, stderr string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake ssh client is a shell script")
	}
	bin := filepath.Join(t.TempDir(), "ssh")
	script := "#!/bin/sh\necho '" + stderr + "' >&2\nexit " + code + "\n"
	//nolint:gosec // the fake ssh client must be executable
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestApplyClassifiesHostErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		code, stderr  string
		wantTransport bool
	}{
		{
			name:          "host key failure is a transport error",
			code:          "255",
			stderr:        "Host key verification failed.",
			wantTransport: true,
		},
		{
			name:          "authentication failure is a transport error",
			code:          "255",
			stderr:        "agent@example.invalid: Permission denied (publickey).",
			wantTransport: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			host, err := hostexec.SSH("agent@example.invalid",
				hostexec.WithSSHBinary(fakeSSH(t, tt.code, tt.stderr)),
				hostexec.WithoutMultiplexing())
			if err != nil {
				t.Fatal(err)
			}
			tree, err := settings.NewTree(nil)
			if err != nil {
				t.Fatal(err)
			}
			err = settings.Apply(t.Context(), host, "/srv/work", tree)
			if err == nil {
				t.Fatal("Apply succeeded against a failing host")
			}
			if errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a host failure was classified as a missing path: %v", err)
			}
			var te *hostexec.TransportError
			if got := errors.As(err, &te); got != tt.wantTransport {
				t.Errorf("errors.As(*TransportError) = %v, want %v: %v", got, tt.wantTransport, err)
			}
			if _, ok := errors.AsType[*hostexec.ExitError](err); ok {
				t.Errorf("a transport failure matched *ExitError: %v", err)
			}
		})
	}
}
