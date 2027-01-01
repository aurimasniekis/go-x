package trust_test

import (
	"bytes"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/pki/trust"
)

const dir = "/run/trust"

var overlay = trust.Overlay{Path: "/etc/ssl/certs/ca-certificates.crt", Anchor: "/a.crt"}

func input(tb testing.TB) trust.Input {
	tb.Helper()
	public := newBundle(tb, newCA(tb, "public", far).cert)
	managed := newBundle(tb, newCA(tb, "managed", far).cert)
	return trust.Input{Full: public.With(managed), Extra: managed, Dir: dir, Overlays: []trust.Overlay{overlay}}
}

func data(tb testing.TB, p trust.Plan, name string) []byte {
	tb.Helper()
	i := slices.IndexFunc(p.Files, func(f trust.File) bool { return f.Name == name })
	if i < 0 {
		tb.Fatalf("no file %s", name)
	}
	return p.Files[i].Data
}

// The table of the adapters: what each sets, and which set of roots it gets.
func TestAdaptersGetTheirRoots(t *testing.T) {
	t.Parallel()
	const full, extra = dir + "/full.pem", dir + "/extra.pem"
	want := map[string]map[string]string{
		"system":  nil,
		"openssl": {"SSL_CERT_FILE": full},
		"curl":    {"CURL_CA_BUNDLE": full},
		"git":     {"GIT_SSL_CAINFO": full},
		"node":    {"NODE_EXTRA_CA_CERTS": extra},
		"python":  {"REQUESTS_CA_BUNDLE": full, "PIP_CERT": full},
		"uv":      {"SSL_CERT_FILE": full},
		"deno":    {"DENO_CERT": extra},
		"cargo":   {"CARGO_HTTP_CAINFO": full},
		"aws":     {"AWS_CA_BUNDLE": full},
		"java":    {"JAVA_TOOL_OPTIONS": "-Djavax.net.ssl.trustStore=" + dir + "/trust.p12"},
	}
	in := input(t)
	store, err := in.Full.PKCS12()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range trust.Defaults() {
		names = append(names, a.Name())
		p, err := trust.Prepare(in, a)
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(p.Env, want[a.Name()]) {
			t.Errorf("%s: Env = %v, want %v", a.Name(), p.Env, want[a.Name()])
		}
		for _, f := range p.Files {
			wantData := map[string][]byte{"full.pem": in.Full.PEM(), "extra.pem": in.Extra.PEM(), "trust.p12": store}[f.Name]
			if !bytes.Equal(f.Data, wantData) {
				t.Errorf("%s: %s holds the wrong roots", a.Name(), f.Name)
			}
		}
		// Apart from the system adapter, an adapter writes only the file it points at.
		if a.Name() != "system" && len(p.Files) != 1 {
			t.Errorf("%s: %d files", a.Name(), len(p.Files))
		}
	}
	if len(names) != len(want) {
		t.Fatalf("adapters = %v", names)
	}
}

func TestPrepare(t *testing.T) {
	t.Parallel()
	in := input(t)
	p, err := trust.Prepare(in, trust.Defaults()...)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, f := range p.Files {
		files = append(files, f.Name)
		if f.Mode != 0o644 {
			t.Errorf("%s: mode %v", f.Name, f.Mode)
		}
	}
	if !slices.Equal(files, []string{"extra.pem", "full.pem", "trust.p12"}) {
		t.Fatalf("files = %v", files)
	}
	want := overlay
	want.File = trust.FullFile
	if !slices.Equal(p.Overlays, []trust.Overlay{want}) {
		t.Fatalf("overlays = %v", p.Overlays)
	}
	again, err := trust.Prepare(in, trust.Defaults()...)
	if err != nil || again.Digest != p.Digest || p.Digest == "" {
		t.Fatalf("digest is not stable: %v", err)
	}
	in.Dir = "/other"
	other, err := trust.Prepare(in, trust.Defaults()...)
	if err != nil || other.Digest == p.Digest {
		t.Fatalf("digest does not follow the plan: %v", err)
	}
}

// The managed roots are in the full file even if the caller left them out.
func TestPrepareAddsExtraToFull(t *testing.T) {
	t.Parallel()
	in := input(t)
	in.Full = newBundle(t, newCA(t, "public", far).cert)
	p, err := trust.Prepare(in, trust.Defaults()...)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data(t, p, "full.pem"), in.Full.With(in.Extra).PEM()) {
		t.Fatal("full.pem misses the managed root")
	}
	if !bytes.Equal(data(t, p, "extra.pem"), in.Extra.PEM()) {
		t.Fatal("extra.pem holds more than the managed root")
	}
}

func TestUserVariablesSurvive(t *testing.T) {
	t.Parallel()
	in := input(t)
	in.Env = map[string]string{
		"SSL_CERT_FILE":       "/mine/secret-value.pem",
		"NODE_EXTRA_CA_CERTS": "",
		"JAVA_TOOL_OPTIONS":   "-Xmx1g",
		"HOME":                "/root",
	}
	before := maps.Clone(in.Env)
	p, err := trust.Prepare(in, trust.Defaults()...)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(in.Env, before) {
		t.Fatal("the input changed")
	}
	for _, name := range []string{"SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS"} {
		if v, ok := p.Env[name]; ok {
			t.Errorf("%s set to %q", name, v)
		}
	}
	if got, want := p.Env["JAVA_TOOL_OPTIONS"], "-Xmx1g -Djavax.net.ssl.trustStore="+dir+"/trust.p12"; got != want {
		t.Errorf("JAVA_TOOL_OPTIONS = %q, want %q", got, want)
	}
	report := strings.Join(p.Warnings, "\n")
	for _, want := range []string{"openssl: SSL_CERT_FILE is set by the user", "uv: SSL_CERT_FILE", "node: NODE_EXTRA_CA_CERTS"} {
		if !strings.Contains(report, want) {
			t.Errorf("warnings miss %q: %v", want, p.Warnings)
		}
	}
	if strings.Contains(report, "secret-value") {
		t.Error("a warning holds the user's value")
	}
}

func TestJavaOptions(t *testing.T) {
	t.Parallel()
	const option = "-Djavax.net.ssl.trustStore=" + dir + "/trust.p12"
	tests := []struct{ name, user, want string }{
		{name: "empty", user: "", want: option},
		{name: "own trust store", user: "-Djavax.net.ssl.trustStore=/mine.jks", want: ""},
		{name: "own store type", user: "-Xmx1g -Djavax.net.ssl.trustStoreType=PKCS11", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := input(t)
			in.Env = map[string]string{"JAVA_TOOL_OPTIONS": tc.user}
			p, err := trust.Prepare(in, trust.Defaults()...)
			if err != nil {
				t.Fatal(err)
			}
			if got := p.Env["JAVA_TOOL_OPTIONS"]; got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if tc.want == "" && !slices.ContainsFunc(p.Warnings, func(w string) bool { return strings.Contains(w, "already sets a trust store") }) {
				t.Fatalf("not reported: %v", p.Warnings)
			}
		})
	}
}

// custom is an adapter of an application.
type custom struct {
	res trust.Result
	err error
}

func (custom) Name() string { return "custom" }

func (c custom) Adapt(in trust.Input) (trust.Result, error) {
	clear(in.Env) // an adapter cannot change what the others see
	return c.res, c.err
}

// forbiddenVariables turn certificate verification off.
var forbiddenVariables = []string{
	"NODE_TLS_REJECT_UNAUTHORIZED", "NPM_CONFIG_STRICT_SSL", "npm_config_strict_ssl", "YARN_STRICT_SSL",
	"YARN_ENABLE_STRICT_SSL", "GIT_SSL_NO_VERIFY", "PYTHONHTTPSVERIFY", "PIP_TRUSTED_HOST", "UV_INSECURE_HOST",
	"CONDA_SSL_VERIFY", "CURL_INSECURE", "SSL_NO_VERIFY", "GOINSECURE", "DENO_TLS_CA_STORE",
	"CARGO_HTTP_CHECK_REVOKE", "PERL_LWP_SSL_VERIFY_HOSTNAME", "BUNDLE_SSL_VERIFY_MODE",
}

func TestNoForbiddenVariable(t *testing.T) {
	t.Parallel()
	in := input(t)
	p, err := trust.Prepare(in, trust.Defaults()...)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range forbiddenVariables {
		for set := range p.Env {
			if strings.EqualFold(set, name) {
				t.Errorf("the built-in adapters set %s", set)
			}
		}
		for _, v := range p.Env {
			if strings.Contains(v, name) {
				t.Errorf("a value names %s", name)
			}
		}
		_, err := trust.Prepare(in, custom{res: trust.Result{Env: map[string]string{name: "0"}}})
		if !errors.Is(err, trust.ErrForbiddenVariable) {
			t.Errorf("%s from a custom adapter: %v", name, err)
		}
	}
}

func TestPrepareRefuses(t *testing.T) {
	t.Parallel()
	good := input(t)
	boom := errors.New("boom")
	f := trust.File{Name: "a", Data: []byte("1")}
	result := func(r trust.Result) []trust.Adapter { return []trust.Adapter{custom{res: r}} }
	tests := []struct {
		name     string
		change   func(*trust.Input)
		adapters []trust.Adapter
		err      error
	}{
		{name: "no full", change: func(in *trust.Input) { in.Full = trust.Bundle{} }, err: trust.ErrEmptyBundle},
		{name: "no extra", change: func(in *trust.Input) { in.Extra = trust.Bundle{} }, err: trust.ErrEmptyBundle},
		{name: "no dir", change: func(in *trust.Input) { in.Dir = "" }, err: trust.ErrInvalidInput},
		{name: "relative dir", change: func(in *trust.Input) { in.Dir = "run" }, err: trust.ErrInvalidInput},
		{name: "unclean dir", change: func(in *trust.Input) { in.Dir = "/run/../x" }, err: trust.ErrInvalidInput},
		{name: "dir with space", change: func(in *trust.Input) { in.Dir = "/a b" }, err: trust.ErrInvalidInput},
		{name: "dir with quote", change: func(in *trust.Input) { in.Dir = "/a\"b" }, err: trust.ErrInvalidInput},
		{name: "dir with backslash", change: func(in *trust.Input) { in.Dir = "/a\\b" }, err: trust.ErrInvalidInput},
		{name: "dir with control character", change: func(in *trust.Input) { in.Dir = "/a\x01b" }, err: trust.ErrInvalidInput},
		{name: "relative overlay path", adapters: result(trust.Result{Files: []trust.File{f}, Overlays: []trust.Overlay{{Path: "p", File: "a"}}}), err: trust.ErrInvalidInput},
		{name: "odd overlay path", adapters: result(trust.Result{Files: []trust.File{f}, Overlays: []trust.Overlay{{Path: "/a:b", File: "a"}}}), err: trust.ErrInvalidInput},
		{name: "unclean overlay path", adapters: result(trust.Result{Files: []trust.File{f}, Overlays: []trust.Overlay{{Path: "/a/../b", File: "a"}}}), err: trust.ErrInvalidInput},
		{name: "odd overlay anchor", adapters: result(trust.Result{Files: []trust.File{f}, Overlays: []trust.Overlay{{Path: "/p", Anchor: "x", File: "a"}}}), err: trust.ErrInvalidInput},
		{name: "odd overlay of the input", change: func(in *trust.Input) {
			in.Overlays = []trust.Overlay{{Path: "/a,b"}}
		}, adapters: trust.Defaults(), err: trust.ErrInvalidInput},
		{name: "variables without names", adapters: []trust.Adapter{trust.Variables("x", trust.Full)}, err: trust.ErrInvalidInput},
		{name: "variables with unknown roots", adapters: []trust.Adapter{trust.Variables("x", trust.Roots(9), "X")}, err: trust.ErrInvalidInput},
		{name: "nil adapter", adapters: []trust.Adapter{nil}, err: trust.ErrInvalidInput},
		{name: "adapter error", adapters: []trust.Adapter{custom{err: boom}}, err: boom},
		{name: "file with a path", adapters: result(trust.Result{Files: []trust.File{{Name: "a/b"}}}), err: trust.ErrInvalidInput},
		{name: "hidden file", adapters: result(trust.Result{Files: []trust.File{{Name: ".."}}}), err: trust.ErrInvalidInput},
		{name: "private key", adapters: result(trust.Result{Files: []trust.File{{Name: "k", Data: keyPEM(t, "PRIVATE KEY")}}}), err: trust.ErrPrivateKey},
		{name: "two contents", adapters: []trust.Adapter{
			custom{res: trust.Result{Files: []trust.File{f}}},
			custom{res: trust.Result{Files: []trust.File{{Name: "a", Data: []byte("2")}}}},
		}, err: trust.ErrConflict},
		{name: "two modes", adapters: []trust.Adapter{
			custom{res: trust.Result{Files: []trust.File{f}}},
			custom{res: trust.Result{Files: []trust.File{{Name: "a", Mode: 0o600, Data: f.Data}}}},
		}, err: trust.ErrConflict},
		{name: "two values", adapters: []trust.Adapter{
			custom{res: trust.Result{Env: map[string]string{"A": "1"}}},
			custom{res: trust.Result{Env: map[string]string{"A": "2"}}},
		}, err: trust.ErrConflict},
		{name: "two overlays", adapters: []trust.Adapter{
			custom{res: trust.Result{Files: []trust.File{f}, Overlays: []trust.Overlay{{Path: "/p", File: "a"}}}},
			custom{res: trust.Result{Overlays: []trust.Overlay{{Path: "/p", File: "b"}}}},
		}, err: trust.ErrConflict},
		{name: "overlay without its file", adapters: result(trust.Result{Overlays: []trust.Overlay{{Path: "/p", File: "a"}}}), err: trust.ErrInvalidInput},
		{name: "bad variable name", adapters: result(trust.Result{Env: map[string]string{"A=B": "1"}}), err: trust.ErrInvalidInput},
		{name: "bad variable value", adapters: result(trust.Result{Env: map[string]string{"A": "\x00"}}), err: trust.ErrInvalidInput},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := good
			if tc.change != nil {
				tc.change(&in)
			}
			p, err := trust.Prepare(in, tc.adapters...)
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if p.Files != nil || p.Env != nil {
				t.Fatal("a plan with an error")
			}
		})
	}
}

func TestPrepareMergesEqualResults(t *testing.T) {
	t.Parallel()
	a := custom{res: trust.Result{
		Files:    []trust.File{{Name: "a", Mode: fs.FileMode(0o644), Data: []byte("1")}},
		Env:      map[string]string{"A": "1"},
		Overlays: []trust.Overlay{{Path: "/p", File: "a"}},
		Warnings: []string{"w"},
	}}
	in := input(t)
	in.Full = in.Full.With(skipping(t))
	p, err := trust.Prepare(in, a, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || len(p.Overlays) != 1 || len(p.Warnings) != 2 || p.Env["A"] != "1" {
		t.Fatalf("plan = %+v", p)
	}
	if !strings.Contains(p.Warnings[0], "1 certificates of the image's bundle could not be read") {
		t.Fatalf("skipped certificates are not reported: %v", p.Warnings)
	}
}

func warned(p trust.Plan, part string) bool {
	return slices.ContainsFunc(p.Warnings, func(w string) bool { return strings.Contains(w, part) })
}

func TestWarnings(t *testing.T) {
	t.Parallel()
	in := input(t)
	p, err := trust.Prepare(in, trust.Defaults()...)
	if err != nil {
		t.Fatal(err)
	}
	if warned(p, "no root beyond Extra") || warned(p, "can turn certificate verification off") || warned(p, "system: no system bundle") {
		t.Fatalf("unexpected warnings: %v", p.Warnings)
	}

	in.Full, in.Overlays = in.Extra, nil
	in.Env = map[string]string{"NODE_TLS_REJECT_UNAUTHORIZED": "0", "npm_config_strict_ssl": "false"}
	p, err = trust.Prepare(in, trust.Defaults()...)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"no root beyond Extra", "NODE_TLS_REJECT_UNAUTHORIZED is set by the user", "npm_config_strict_ssl is set by the user",
		"system: no system bundle",
	} {
		if !warned(p, want) {
			t.Errorf("no warning %q: %v", want, p.Warnings)
		}
	}
}

// meddler changes everything it is given.
type meddler struct{}

func (meddler) Name() string { return "meddler" }

func (meddler) Adapt(in trust.Input) (trust.Result, error) {
	delete(in.Env, "SSL_CERT_FILE")
	in.Env["NEW"] = "1"
	in.Overlays[0] = trust.Overlay{Path: "/elsewhere"}
	return trust.Result{}, nil
}

func TestPrepareCopies(t *testing.T) {
	t.Parallel()
	in := input(t)
	in.Env = map[string]string{"SSL_CERT_FILE": "/mine.pem"}
	shared := []byte("1")
	give := custom{res: trust.Result{Files: []trust.File{{Name: "a", Data: shared}}}}
	p, err := trust.Prepare(in, append([]trust.Adapter{meddler{}, give}, trust.Defaults()...)...)
	if err != nil {
		t.Fatal(err)
	}
	shared[0] = '2'
	if string(data(t, p, "a")) != "1" {
		t.Error("the plan shares file data with the adapter")
	}
	if len(in.Env) != 1 || in.Overlays[0] != overlay {
		t.Errorf("an adapter changed the input: %v %v", in.Env, in.Overlays)
	}
	if p.Env["SSL_CERT_FILE"] != "" || p.Overlays[0].Path != overlay.Path {
		t.Errorf("an adapter changed what the others saw: %v %v", p.Env, p.Overlays)
	}
}

// The digest follows the overlays and the modes of the files.
func TestDigest(t *testing.T) {
	t.Parallel()
	in := input(t)
	digest := func(mode fs.FileMode, o trust.Overlay) string {
		p, err := trust.Prepare(in, custom{res: trust.Result{
			Files:    []trust.File{{Name: "a", Mode: mode}},
			Overlays: []trust.Overlay{o},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return p.Digest
	}
	base := digest(0o644, trust.Overlay{Path: "/p", File: "a"})
	for name, other := range map[string]string{
		"mode":   digest(0o600, trust.Overlay{Path: "/p", File: "a"}),
		"path":   digest(0o644, trust.Overlay{Path: "/q", File: "a"}),
		"anchor": digest(0o644, trust.Overlay{Path: "/p", Anchor: "/x", File: "a"}),
	} {
		if other == base {
			t.Errorf("the digest ignores the %s", name)
		}
	}
}

// skipping is a bundle of an image with one certificate that cannot be read.
func skipping(tb testing.TB) trust.Bundle {
	tb.Helper()
	pem := slices.Concat(
		[]byte("-----BEGIN CERTIFICATE-----\nAQID\n-----END CERTIFICATE-----\n"),
		newBundle(tb, newCA(tb, "image", far).cert).PEM(),
	)
	b, _, err := trust.FromImage(fstest.MapFS{debian: file(pem)})
	if err != nil {
		tb.Fatal(err)
	}
	return b
}

func BenchmarkPrepare(b *testing.B) {
	in := input(b)
	for b.Loop() {
		if _, err := trust.Prepare(in, trust.Defaults()...); err != nil {
			b.Fatal(err)
		}
	}
}
