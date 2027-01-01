package roles_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/pki/trust"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/roles"
)

// executed records what the exec role would have replaced itself with.
type executed struct {
	paths []string
	argv  []string
	env   []string
	// errs are the errors of the calls, in order; after them Exec succeeds.
	errs []error
}

func (e *executed) exec(path string, argv, env []string) error {
	e.paths = append(e.paths, path)
	e.argv, e.env = slices.Clone(argv), slices.Clone(env)
	if len(e.errs) >= len(e.paths) {
		return e.errs[len(e.paths)-1]
	}
	return nil
}

// configured returns a configuration directory with c.
func configured(t *testing.T, c bootstrap.Config) string {
	t.Helper()
	content, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, dir, bootstrap.ConfigFile, string(content))
	return dir
}

// ca returns a new CA certificate as PEM.
func ca(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// trustDir writes the files of pki/trust, with the store for Java or without.
func trustDir(t *testing.T, store bool) string {
	t.Helper()
	dir := t.TempDir()
	extra := ca(t)
	writeFile(t, dir, trust.ExtraFile, extra)
	writeFile(t, dir, trust.FullFile, ca(t)+extra)
	if store {
		writeFile(t, dir, trust.PKCS12File, "not read")
	}
	return dir
}

func lookup(env []string, name string) (string, bool) {
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value, true
		}
	}
	return "", false
}

func TestExecRole(t *testing.T) {
	t.Parallel()
	report := filepath.Join(t.TempDir(), "report.json")
	dir := configured(t, bootstrap.Config{
		Env:    map[string]string{"ADDED": "a", "SET": "not used", "EMPTY": "not used", "BOTH": "env"},
		Force:  map[string]string{"FORCED": "f", "BOTH": "force"},
		Report: report,
	})
	environ := []string{"PATH=/bin", "SET=user", "EMPTY=", "FORCED=old", "OTHER=x=y"}
	var e executed
	// "exec" and "--" may be left out.
	for _, args := range [][]string{
		{"exec", "--config", dir, "--", "/bin/tool", "", "a b"},
		{"exec", "--config=" + dir, "/bin/tool", "", "a b"},
		{"--config", dir, "--", "/bin/tool", "", "a b"},
	} {
		e = executed{}
		code, out, errOut := process(t.Context(), roles.Process{Environ: environ, Exec: e.exec}, args...)
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("%q: exit = %d: %s%s", args, code, out, errOut)
		}
		if !slices.Equal(e.paths, []string{"/bin/tool"}) || !slices.Equal(e.argv, []string{"/bin/tool", "", "a b"}) {
			t.Errorf("%q: paths %q, argv %q", args, e.paths, e.argv)
		}
	}
	want := []string{"PATH=/bin", "SET=user", "EMPTY=", "FORCED=f", "OTHER=x=y", "ADDED=a", "BOTH=force"}
	if !slices.Equal(e.env, want) {
		t.Errorf("env = %q, want %q", e.env, want)
	}
	if !slices.Equal(environ, []string{"PATH=/bin", "SET=user", "EMPTY=", "FORCED=old", "OTHER=x=y"}) {
		t.Errorf("the given environment was changed: %q", environ)
	}

	got := readReport(t, report)
	if got.Protocol != bootstrap.Protocol || got.Version == "" ||
		!slices.Equal(got.Set, []string{"ADDED"}) || !slices.Equal(got.Forced, []string{"BOTH", "FORCED"}) ||
		!slices.Equal(got.Kept, []string{"EMPTY", "SET"}) {
		t.Errorf("report = %+v", got)
	}
}

func readReport(t *testing.T, path string) bootstrap.Report {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r bootstrap.Report
	if err := json.Unmarshal(content, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestExecRoleTrust(t *testing.T) {
	t.Parallel()
	dir := trustDir(t, true)
	report := filepath.Join(t.TempDir(), "report.json")
	// A link where the report goes is replaced, not followed.
	target := writeFile(t, t.TempDir(), "target", "untouched")
	if err := os.Symlink(target, report); err != nil {
		t.Fatal(err)
	}
	config := configured(t, bootstrap.Config{TrustDir: dir, Report: report})
	var e executed
	environ := []string{"CURL_CA_BUNDLE=/mine", "JAVA_TOOL_OPTIONS=-Xmx1g"}
	_, _, errOut := process(t.Context(), roles.Process{Environ: environ, Exec: e.exec}, "exec", "--config", config, "/bin/true")
	if errOut != "" {
		t.Fatal(errOut)
	}
	for name, want := range map[string]string{
		"SSL_CERT_FILE":       filepath.Join(dir, trust.FullFile),
		"GIT_SSL_CAINFO":      filepath.Join(dir, trust.FullFile),
		"NODE_EXTRA_CA_CERTS": filepath.Join(dir, trust.ExtraFile),
		"CURL_CA_BUNDLE":      "/mine",
		"JAVA_TOOL_OPTIONS":   "-Xmx1g -Djavax.net.ssl.trustStore=" + filepath.Join(dir, trust.PKCS12File),
	} {
		if got, _ := lookup(e.env, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	got := readReport(t, report)
	if !slices.Contains(got.Set, "SSL_CERT_FILE") || slices.Contains(got.Set, "CURL_CA_BUNDLE") ||
		!slices.ContainsFunc(got.Warnings, func(w string) bool { return strings.HasPrefix(w, "curl:") }) {
		t.Errorf("report = %+v", got)
	}
	if content, err := os.ReadFile(target); err != nil || string(content) != "untouched" {
		t.Errorf("the target of the link: %q, %v", content, err)
	}
}

func TestExecRoleTrustWithoutJavaStore(t *testing.T) {
	t.Parallel()
	report := filepath.Join(t.TempDir(), "report.json")
	config := configured(t, bootstrap.Config{TrustDir: trustDir(t, false), Report: report})
	var e executed
	process(t.Context(), roles.Process{Exec: e.exec}, "exec", "--config", config, "/bin/true")
	if _, ok := lookup(e.env, "JAVA_TOOL_OPTIONS"); ok {
		t.Errorf("env = %q", e.env)
	}
	if got := readReport(t, report); !slices.ContainsFunc(got.Warnings, func(w string) bool { return strings.HasPrefix(w, "java:") }) {
		t.Errorf("warnings = %q", got.Warnings)
	}
}

func TestExecRoleRefuses(t *testing.T) {
	t.Parallel()
	noExtra := t.TempDir()
	writeFile(t, noExtra, trust.FullFile, ca(t))
	keyInBundle := trustDir(t, false)
	writeFile(t, keyInBundle, trust.ExtraFile, "-----BEGIN PRIVATE KEY-----\nsecret\n-----END PRIVATE KEY-----\n")
	pipe := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(pipe, bootstrap.ConfigFile), 0o600); err != nil {
		t.Fatal(err)
	}
	newer := t.TempDir()
	writeFile(t, newer, bootstrap.ConfigFile, `{"protocol":2}`)

	tests := map[string]string{
		"unknown protocol":            newer,
		"no document":                 t.TempDir(),
		"a pipe":                      pipe,
		"no trust files":              configured(t, bootstrap.Config{TrustDir: t.TempDir()}),
		"one trust file":              configured(t, bootstrap.Config{TrustDir: noExtra}),
		"a private key in the bundle": configured(t, bootstrap.Config{TrustDir: keyInBundle}),
		"a trust directory in spaces": configured(t, bootstrap.Config{TrustDir: "/no such"}),
	}
	for name, dir := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var e executed
			code, _, errOut := process(t.Context(), roles.Process{Exec: e.exec}, "exec", "--config", dir, "/bin/true")
			if code != bootstrap.ExitError || e.paths != nil || errOut == "" || strings.Contains(errOut, "secret") {
				t.Errorf("exit = %d, executed %q: %s", code, e.paths, errOut)
			}
		})
	}
}

// The token of the relay is nothing the exec role reads or hands on.
func TestExecRoleNeverSeesTheToken(t *testing.T) {
	t.Parallel()
	report := filepath.Join(t.TempDir(), "report.json")
	dir := configured(t, bootstrap.Config{Report: report, TrustDir: trustDir(t, false)})
	const secret = "token-4be1c07a"
	writeFile(t, dir, bootstrap.TokenFile, secret)
	var e executed
	_, out, errOut := process(t.Context(), roles.Process{Exec: e.exec}, "exec", "--config", dir, "/bin/true")
	content, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	if all := out + errOut + string(content) + strings.Join(e.env, " "); strings.Contains(all, secret) {
		t.Errorf("the token shows: %s", all)
	}
}

func TestExecRoleStartsWithoutReport(t *testing.T) {
	t.Parallel()
	nowhere := filepath.Join(t.TempDir(), "none", "report.json")
	directory := t.TempDir()
	for _, report := range []string{nowhere, directory} {
		config := configured(t, bootstrap.Config{Report: report})
		var e executed
		_, _, errOut := process(t.Context(), roles.Process{Exec: e.exec}, "exec", "--config", config, "/bin/true")
		if len(e.paths) != 1 || !strings.Contains(errOut, "report not written") {
			t.Errorf("executed %q: %s", e.paths, errOut)
		}
		if !missing(nowhere) {
			t.Error("a report appeared")
		}
		left, err := filepath.Glob(filepath.Join(filepath.Dir(report), ".bootstrap-report-*"))
		if err != nil || len(left) != 0 {
			t.Errorf("temporary files: %q, %v", left, err)
		}
	}
}

func TestExecRoleSearchesPath(t *testing.T) {
	t.Parallel()
	config := configured(t, bootstrap.Config{})
	exists := filepath.Dir(writeFile(t, t.TempDir(), "tool", ""))
	noEntry := &fs.PathError{Op: "exec", Path: "x", Err: syscall.ENOENT}
	tests := map[string]struct {
		environ []string
		errs    []error
		paths   []string
		code    int
	}{
		"second directory": {[]string{"PATH=/a:/b"}, []error{noEntry}, []string{"/a/tool", "/b/tool"}, 0},
		"relative":         {[]string{"PATH=:rel"}, []error{syscall.ENOTDIR}, []string{"./tool", "rel/tool"}, 0},
		"none":             {[]string{"PATH=/a:/b"}, []error{noEntry, noEntry}, []string{"/a/tool", "/b/tool"}, bootstrap.ExitNotFound},
		"empty PATH":       {[]string{"PATH="}, []error{noEntry}, []string{}, bootstrap.ExitNotFound},
		"no PATH": {
			nil,
			[]error{noEntry, noEntry, noEntry, noEntry, noEntry, noEntry},
			[]string{"/usr/local/sbin/tool", "/usr/local/bin/tool", "/usr/sbin/tool", "/usr/bin/tool", "/sbin/tool", "/bin/tool"},
			bootstrap.ExitNotFound,
		},
		"not executable": {
			[]string{"PATH=" + exists + ":/b"},
			[]error{syscall.EACCES, noEntry},
			[]string{exists + "/tool", "/b/tool"},
			bootstrap.ExitCannotExec,
		},
		"a later one runs": {[]string{"PATH=" + exists + ":/b"}, []error{syscall.EACCES}, []string{exists + "/tool", "/b/tool"}, 0},
		"unreadable directory": {
			[]string{"PATH=/no/such:/b"},
			[]error{syscall.EACCES, noEntry},
			[]string{"/no/such/tool", "/b/tool"},
			bootstrap.ExitNotFound,
		},
		"bad format stops": {[]string{"PATH=/a:/b"}, []error{syscall.ENOEXEC}, []string{"/a/tool"}, bootstrap.ExitCannotExec},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := executed{errs: tt.errs}
			code, _, _ := process(t.Context(), roles.Process{Environ: tt.environ, Exec: e.exec}, "exec", "--config", config, "tool")
			if !slices.Equal(e.paths, tt.paths) {
				t.Errorf("paths = %q, want %q", e.paths, tt.paths)
			}
			if code != tt.code {
				t.Errorf("exit = %d, want %d", code, tt.code)
			}
		})
	}
}
