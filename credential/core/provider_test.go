package credential_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	credential "github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/credential/core/credentialtest"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func material(t *testing.T, p credential.Provider) credential.Material {
	t.Helper()
	m, err := p.Material(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestStaticConforms(t *testing.T) {
	t.Parallel()
	credentialtest.Run(t, func(*testing.T) credential.Provider { return credential.Static(secret) })
}

func TestFileConforms(t *testing.T) {
	t.Parallel()
	credentialtest.Run(t, func(t *testing.T) credential.Provider {
		t.Helper()
		path := filepath.Join(t.TempDir(), "token")
		writeFile(t, path, secret)
		return credential.File(path)
	})
}

func TestEnv(t *testing.T) {
	const name = "CREDENTIAL_TEST_TOKEN"
	t.Setenv(name, "one")
	p := credential.Env(name, credential.WithUsername("bob"), nil)
	a := material(t, p)
	if a.Secret.Reveal() != "one" || a.Username != "bob" {
		t.Errorf("got username %q", a.Username)
	}
	if b := material(t, p); b.Version != a.Version {
		t.Error("version changed without a change")
	}
	t.Setenv(name, "two")
	if b := material(t, p); b.Secret.Reveal() != "two" || b.Version == a.Version {
		t.Error("change not seen")
	}
	t.Setenv(name, "")
	if _, err := p.Material(t.Context(), ""); !errors.Is(err, credential.ErrUnavailable) {
		t.Errorf("empty: %v", err)
	}
}

func TestFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "token")
	p := credential.File(path)
	if _, err := p.Material(t.Context(), ""); !errors.Is(err, credential.ErrUnavailable) || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	writeFile(t, path, "one\r\n\n")
	a := material(t, p)
	if a.Secret.Reveal() != "one" {
		t.Error("line breaks not trimmed")
	}
	writeFile(t, path, "two\n") // the same size, possibly the same time stamp
	if b := material(t, p); b.Secret.Reveal() != "two" || b.Version == a.Version {
		t.Error("change not seen")
	}
	for name, content := range map[string]string{"empty": "\n", "too large": strings.Repeat("x", credential.MaxFileSize+1)} {
		writeFile(t, path, content)
		if _, err := p.Material(t.Context(), ""); !errors.Is(err, credential.ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := credential.File(t.TempDir()).Material(t.Context(), ""); !errors.Is(err, credential.ErrUnavailable) {
		t.Errorf("directory: %v", err)
	}
}

func TestStaticEmpty(t *testing.T) {
	t.Parallel()
	if _, err := credential.Static("").Material(t.Context(), ""); !errors.Is(err, credential.ErrUnavailable) {
		t.Errorf("error = %v", err)
	}
}
