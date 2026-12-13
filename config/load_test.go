package config_test

import (
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/config"
)

func TestLoadDefaults(t *testing.T) {
	t.Parallel()
	got, err := config.Load[testConfig](config.Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := got.Config
	if c.Name != "demo" || c.HTTP.Addr != ":8080" || c.HTTP.ReadTimeout != 30*time.Second ||
		c.HTTP.MaxBody != config.MiB || c.DB.Pool != 4 || c.Retention != config.Duration(7*24*time.Hour) {
		t.Errorf("defaults = %+v", c)
	}
	if c.DB.Password.IsSet() || c.Ratio != nil || c.Tags != nil {
		t.Errorf("unset keys have values: %+v", c)
	}
	if got.File != "" || got.Dotenv != "" || got.UnknownEnv != nil {
		t.Errorf("File, Dotenv, UnknownEnv = %q, %q, %v", got.File, got.Dotenv, got.UnknownEnv)
	}
	for _, key := range []string{"name", "http.addr", "db.password", "routes"} {
		if s := got.Sources[key]; s.Layer != config.LayerDefault {
			t.Errorf("Sources[%s] = %v, want default", key, s)
		}
	}
}

func TestLoadLayers(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"config.yaml": file("name: from-file\nhttp:\n  addr: \":9000\"\n  read_timeout: 1m\ndb:\n  pool: 8\ntags: [a, b]\n" +
			"labels:\n  team: core\nratio: 0.5\nbind: 192.0.2.1\nroutes:\n  - path: /a\n    backends: [x, y]\n"),
	}
	e := env{"APP_HTTP_ADDR": ":9100", "APP_DB_POOL": "16", "APP_BIND_ADDR": "192.0.2.7", "APP_LABELS": "team=edge, tier=1"}
	opts := testOptions(fsys, e)
	opts.Flags = map[string]string{"db.pool": "32", "debug": "true"}
	got, err := config.Load[testConfig](opts)
	if err != nil {
		t.Fatal(err)
	}
	c := got.Config
	checks := []struct {
		name      string
		got, want any
	}{
		{"name from file", c.Name, "from-file"},
		{"addr from env", c.HTTP.Addr, ":9100"},
		{"read_timeout from file", c.HTTP.ReadTimeout, time.Minute},
		{"pool from flag", c.DB.Pool, 32},
		{"debug from flag", c.Debug, true},
		{"tags from file", c.Tags, []string{"a", "b"}},
		{"labels from env", c.Labels, map[string]string{"team": "edge", "tier": "1"}},
		{"ratio from file", *c.Ratio, 0.5},
		{"bind from env tag", c.Bind, netip.MustParseAddr("192.0.2.7")},
		{"routes from file", c.Routes, []route{{Path: "/a", Backends: []string{"x", "y"}}}},
		{"max_body default", c.HTTP.MaxBody, config.MiB},
	}
	for _, ch := range checks {
		if !reflect.DeepEqual(ch.got, ch.want) {
			t.Errorf("%s: got %#v, want %#v", ch.name, ch.got, ch.want)
		}
	}
	sources := map[string]string{
		"name":              "file config.yaml:1",
		"http.addr":         "env APP_HTTP_ADDR",
		"http.read_timeout": "file config.yaml:4",
		"db.pool":           "flag --db.pool",
		"bind":              "env APP_BIND_ADDR",
		"routes":            "file config.yaml:12",
		"http.max_body":     "default",
	}
	for key, want := range sources {
		if s := got.Sources[key].String(); s != want {
			t.Errorf("Sources[%s] = %q, want %q", key, s, want)
		}
	}
	if got.File != "config.yaml" {
		t.Errorf("File = %q", got.File)
	}
}

func TestLoadProblems(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		yaml  string
		env   env
		flags map[string]string
		max   int64
		files map[string]string
		is    error
		want  string
	}{
		{name: "unknown key", yaml: "http:\n  adr: x\n", is: config.ErrUnknownKey, want: "file config.yaml:2: http.adr: unknown key"},
		{name: "unknown top key", yaml: "nme: x\n", is: config.ErrUnknownKey, want: "nme: unknown key"},
		{name: "skipped field is unknown", yaml: "hidden: x\n", is: config.ErrUnknownKey, want: "hidden: unknown key"},
		{name: "unknown key in list item", yaml: "routes:\n  - path: /a\n    bogus: 1\n", is: config.ErrUnknownKey, want: "routes[0].bogus: unknown key"},
		{name: "duration without unit", yaml: "http:\n  read_timeout: 30\n", is: config.ErrInvalidValue, want: "http.read_timeout: invalid duration"},
		{name: "integer", yaml: "db:\n  pool: many\n", is: config.ErrInvalidValue, want: "file config.yaml:2: db.pool: invalid integer \"many\""},
		{name: "boolean", yaml: "debug: yes\n", is: config.ErrInvalidValue, want: "invalid boolean"},
		{name: "list for string", yaml: "name: [a]\n", is: config.ErrInvalidValue, want: "name: expected a string, got a list"},
		{name: "scalar for group", yaml: "http: 5\n", is: config.ErrInvalidValue, want: "http: expected a mapping, got an integer"},
		{name: "scalar for list", yaml: "tags: a\n", is: config.ErrInvalidValue, want: "tags: expected a list, got a string"},
		{name: "number for list", yaml: "tags: 1.5\n", is: config.ErrInvalidValue, want: "tags: expected a list, got a number"},
		{name: "boolean for group", yaml: "http: true\n", is: config.ErrInvalidValue, want: "http: expected a mapping, got a boolean"},
		{name: "list for map", yaml: "labels: [a]\n", is: config.ErrInvalidValue, want: "labels: expected a mapping, got a list"},
		{name: "list in map", yaml: "labels:\n  a: [b]\n", is: config.ErrInvalidValue, want: "labels.a: expected a string, got a list"},
		{name: "number", yaml: "ratio: lots\n", is: config.ErrInvalidValue, want: "ratio: invalid number"},
		{name: "text unmarshaler", yaml: "bind: nowhere\n", is: config.ErrInvalidValue, want: "invalid netip.Addr"},
		{name: "non-string key", yaml: "labels:\n  [a]: b\n", is: config.ErrInvalidValue, want: "keys must be strings"},
		{name: "duplicate key", yaml: "name: a\nname: b\n", is: config.ErrSyntax, want: "file config.yaml:2: name: duplicate key"},
		{name: "duplicate nested key", yaml: "http:\n  addr: a\n  addr: b\n", is: config.ErrSyntax, want: "http.addr: duplicate key"},
		{name: "syntax", yaml: "name: [a\n", is: config.ErrSyntax, want: "invalid YAML"},
		{name: "two documents", yaml: "name: a\n---\nname: b\n", is: config.ErrSyntax, want: "file config.yaml:3: only one YAML document is allowed"},
		{name: "bad merge", yaml: "http:\n  <<: 5\n", is: config.ErrInvalidValue, want: "a merge (<<) needs a mapping"},
		{name: "inline secret", yaml: "db:\n  password: hunter2\n", is: config.ErrInlineSecret, want: "db.password: a secret must not be written in the file; use file:<path> or env:<NAME>, or set APP_DB_PASSWORD or APP_DB_PASSWORD_FILE"},
		{name: "inline secret in list", yaml: "routes:\n  - token: hunter2\n", is: config.ErrInlineSecret, want: "routes[0].token"},
		{name: "secret not a string", yaml: "db:\n  password: [a]\n", is: config.ErrInvalidValue, want: "expected a secret reference"},
		{name: "missing secret file", yaml: "db:\n  password: file:missing\n", is: fs.ErrNotExist, want: "db.password: cannot read secret file"},
		{name: "missing secret file in list", yaml: "routes:\n  - token: file:missing\n", is: config.ErrSecretUnavailable, want: "routes[0].token"},
		{name: "empty secret file", yaml: "db:\n  password: file:empty\n", files: map[string]string{"empty": "\n"}, is: config.ErrSecretUnavailable, want: "secret file is empty"},
		{name: "unset secret variable", yaml: "db:\n  password: env:NOPE\n", is: config.ErrSecretUnavailable, want: "secret variable named by the reference is not set"},
		{name: "bad variable reference", yaml: "db:\n  password: env:1x\n", is: config.ErrInvalidValue, want: "not a valid variable name"},
		{name: "empty file reference", env: env{"APP_DB_PASSWORD": "file:"}, is: config.ErrInvalidValue, want: "env APP_DB_PASSWORD: db.password: invalid secret reference: file: needs a path"},
		{name: "env integer", env: env{"APP_DB_POOL": "x"}, is: config.ErrInvalidValue, want: "env APP_DB_POOL: db.pool: invalid integer"},
		{name: "env out of range", env: env{"APP_DB_POOL": "99999999999999999999"}, is: config.ErrInvalidValue, want: "out of range"},
		{name: "env map entry", env: env{"APP_LABELS": "a"}, is: config.ErrInvalidValue, want: "invalid map entry \"a\": use key=value"},
		{name: "env secret twice", env: env{"APP_DB_PASSWORD": "x", "APP_DB_PASSWORD_FILE": "p"}, is: config.ErrInvalidValue, want: "set only one of APP_DB_PASSWORD and APP_DB_PASSWORD_FILE"},
		{name: "env secret file missing", env: env{"APP_DB_PASSWORD_FILE": "nope"}, is: config.ErrSecretUnavailable, want: "env APP_DB_PASSWORD_FILE: db.password: cannot read secret file"},
		{name: "unknown flag", flags: map[string]string{"http.adr": "x"}, is: config.ErrUnknownKey, want: "flag --http.adr: no such flag"},
		{name: "secret flag", flags: map[string]string{"db.password": "x"}, is: config.ErrInlineSecret, want: "a secret cannot be set by a flag"},
		{name: "yaml-only flag", flags: map[string]string{"routes": "x"}, is: config.ErrInvalidValue, want: "cannot be set by a flag"},
		{name: "flag value", flags: map[string]string{"http.max_body": "lots"}, is: config.ErrInvalidValue, want: "flag --http.max_body: http.max_body: invalid byte size"},
		{name: "too large", yaml: "name: a-long-name\n", max: 8, is: config.ErrTooLarge, want: "larger than 8 bytes"},
		{name: "too large secret", yaml: "db:\n  password: file:big\n", max: 30, files: map[string]string{"big": strings.Repeat("x", 31)}, is: config.ErrTooLarge, want: "db.password"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fsys := fstest.MapFS{"config.yaml": file(tt.yaml)}
			for name, data := range tt.files {
				fsys[name] = file(data)
			}
			opts := testOptions(fsys, tt.env)
			opts.Flags, opts.MaxFileSize = tt.flags, tt.max
			got, err := config.Load[testConfig](opts)
			if err == nil {
				t.Fatalf("Load = %+v, want an error", got.Config)
			}
			if !errors.Is(err, tt.is) {
				t.Errorf("errors.Is(%v, %v) = false", err, tt.is)
			}
			wantProblem(t, err, tt.want)
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("error shows the secret: %v", err)
			}
		})
	}
}

func TestLoadCollectsProblems(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{"config.yaml": file("nme: a\ndb:\n  pool: x\n")}
	e := env{"APP_DEBUG": "maybe", "APP_HTTP_ADRR": ":1"}
	opts := testOptions(fsys, e)
	opts.Flags = map[string]string{"bogus": "1"}
	_, err := config.Load[testConfig](opts)
	ce, ok := errors.AsType[*config.Error](err)
	if !ok {
		t.Fatalf("error = %v, want *config.Error", err)
	}
	if len(ce.Problems) != 4 {
		t.Fatalf("got %d problems, want 4:\n%v", len(ce.Problems), err)
	}
	if !reflect.DeepEqual(ce.UnknownEnv, []string{"APP_HTTP_ADRR"}) {
		t.Errorf("UnknownEnv = %v", ce.UnknownEnv)
	}
	want := "config: 4 problems:\n  - file config.yaml:1: nme: unknown key\n  - file config.yaml:3: db.pool: invalid integer \"x\"\n" +
		"  - env APP_DEBUG: debug: invalid boolean \"maybe\": use true or false\n  - flag --bogus: no such flag"
	if err.Error() != want {
		t.Errorf("Error() =\n%s\nwant\n%s", err, want)
	}
}

func TestLoadFiles(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		fsys     fstest.MapFS
		optional bool
		is       error
		wantName string
	}{
		{name: "empty file", fsys: fstest.MapFS{"config.yaml": file("")}},
		{name: "comments only", fsys: fstest.MapFS{"config.yaml": file("# nothing\n")}},
		{name: "null document", fsys: fstest.MapFS{"config.yaml": file("~\n")}},
		{name: "null values keep defaults", fsys: fstest.MapFS{"config.yaml": file("name:\nhttp:\nratio: null\n")}},
		{name: "missing optional", fsys: fstest.MapFS{}, optional: true},
		{name: "missing", fsys: fstest.MapFS{}, is: fs.ErrNotExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			opts := testOptions(tt.fsys, nil)
			opts.FileOptional = tt.optional
			got, err := config.Load[testConfig](opts)
			if tt.is != nil {
				if !errors.Is(err, tt.is) {
					t.Fatalf("error = %v, want %v", err, tt.is)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Config.Name != "demo" || got.Config.HTTP.Addr != ":8080" || got.Config.Ratio != nil {
				t.Errorf("defaults lost: %+v", got.Config)
			}
		})
	}
}

func TestLoadSecrets(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		yaml    string
		env     env
		want    string
		wantSrc string
	}{
		{name: "file reference", yaml: "db:\n  password: file:secrets/db\n", want: "s3cret", wantSrc: "file config.yaml:2"},
		{name: "env reference", yaml: "db:\n  password: env:DB_VALUE\n", env: env{"DB_VALUE": "from-var"}, want: "from-var", wantSrc: "file config.yaml:2"},
		{name: "env literal", env: env{"APP_DB_PASSWORD": "literal"}, want: "literal", wantSrc: "env APP_DB_PASSWORD"},
		{name: "env reference in env", env: env{"APP_DB_PASSWORD": "env:DB_VALUE", "DB_VALUE": "x"}, want: "x", wantSrc: "env APP_DB_PASSWORD"}, //nolint:gosec // a reference, not a credential
		{name: "_FILE", env: env{"APP_DB_PASSWORD_FILE": "secrets/db"}, want: "s3cret", wantSrc: "env APP_DB_PASSWORD_FILE"},
		{name: "env beats a broken file reference", yaml: "db:\n  password: file:missing\n", env: env{"APP_DB_PASSWORD": "y"}, want: "y", wantSrc: "env APP_DB_PASSWORD"},
		{name: "empty env is unset", yaml: "db:\n  password: file:secrets/db\n", env: env{"APP_DB_PASSWORD": ""}, want: "s3cret", wantSrc: "file config.yaml:2"},
		{name: "unset", want: "", wantSrc: "default"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fsys := fstest.MapFS{"config.yaml": file(tt.yaml), "secrets/db": file("s3cret\r\n")}
			got, err := config.Load[testConfig](testOptions(fsys, tt.env))
			if err != nil {
				t.Fatal(err)
			}
			if v := got.Config.DB.Password.Value(); v != tt.want {
				t.Errorf("password = %q, want %q", v, tt.want)
			}
			if s := got.Sources["db.password"].String(); s != tt.wantSrc {
				t.Errorf("source = %q, want %q", s, tt.wantSrc)
			}
		})
	}
}

type secretHolder struct {
	Token  *config.Secret           `yaml:"token"`
	Tokens map[string]config.Secret `yaml:"tokens"`
	List   []config.Secret          `yaml:"list"`
}

func TestLoadSecretContainers(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"config.yaml": file("token: env:T\ntokens:\n  a: file:a\nlist: [env:T, file:a]\n"),
		"a":           file("from-a\n"),
	}
	got, err := config.Load[secretHolder](testOptions(fsys, env{"T": "from-t"}))
	if err != nil {
		t.Fatal(err)
	}
	c := got.Config
	if c.Token == nil || c.Token.Value() != "from-t" || c.Tokens["a"].Value() != "from-a" ||
		len(c.List) != 2 || c.List[0].Value() != "from-t" || c.List[1].Value() != "from-a" {
		t.Errorf("secrets = %v %v %v", c.Token, c.Tokens, c.List)
	}
	got, err = config.Load[secretHolder](testOptions(fstest.MapFS{"config.yaml": file("")}, env{"APP_TOKEN_FILE": "a", "a": ""}))
	if err == nil || got != nil {
		t.Fatalf("Load = %v, %v; want a missing file error", got, err)
	}
	wantProblem(t, err, "env APP_TOKEN_FILE: token: cannot read secret file")
}

func TestLoadDotenv(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		".env": file("# local overrides\nAPP_NAME=from-dotenv\nAPP_DB_POOL=7\nAPP_TYPO=1\nAPP_DB_PASSWORD_FILE=pw\nOTHER=x\n"),
		"pw":   file("dotenv-secret"),
	}
	opts := testOptions(fsys, env{"APP_DB_POOL": "9"})
	opts.Path, opts.Dotenv = "", ".env"
	got, err := config.Load[testConfig](opts)
	if err != nil {
		t.Fatal(err)
	}
	c := got.Config
	if c.Name != "from-dotenv" || c.DB.Pool != 9 || c.DB.Password.Value() != "dotenv-secret" {
		t.Errorf("config = %+v", c)
	}
	if s := got.Sources["name"].String(); s != "dotenv APP_NAME (line 2)" {
		t.Errorf("Sources[name] = %q", s)
	}
	if s := got.Sources["db.pool"].String(); s != "env APP_DB_POOL" {
		t.Errorf("Sources[db.pool] = %q", s)
	}
	if got.Dotenv != ".env" || !reflect.DeepEqual(got.UnknownEnv, []string{"APP_TYPO"}) {
		t.Errorf("Dotenv, UnknownEnv = %q, %v", got.Dotenv, got.UnknownEnv)
	}

	opts.Dotenv = "missing.env"
	if got, err = config.Load[testConfig](opts); err != nil || got.Dotenv != "" {
		t.Errorf("missing .env: %v, %v", got, err)
	}

	fsys["bad.env"] = file("A=1\nnot an assignment\n")
	opts.Dotenv = "bad.env"
	_, err = config.Load[testConfig](opts)
	if !errors.Is(err, config.ErrSyntax) {
		t.Fatalf("error = %v, want ErrSyntax", err)
	}
	wantProblem(t, err, "dotenv bad.env (line 2): config: .env line 2: expected NAME=VALUE")
}

func TestLoadUnknownEnv(t *testing.T) {
	t.Parallel()
	e := env{"APP_NAME": "x", "APP_HTTP_ADRR": "y", "APP_DB_PASSWORD_FILE": "", "OTHER": "z", "APP_BIND_ADDR": ""}
	got, err := config.Load[testConfig](config.Options{Prefix: "APP_", LookupEnv: e.lookup, Environ: e.environ})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.UnknownEnv, []string{"APP_HTTP_ADRR"}) {
		t.Errorf("UnknownEnv = %v", got.UnknownEnv)
	}
	// Only LookupEnv set: no report.
	got, err = config.Load[testConfig](config.Options{Prefix: "APP", LookupEnv: e.lookup})
	if err != nil || got.UnknownEnv != nil {
		t.Errorf("UnknownEnv = %v, %v", got.UnknownEnv, err)
	}
}

func TestLoadAliasBomb(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("a0: &a0 {addr: x}\n")
	for i := 1; i < 30; i++ {
		fmt.Fprintf(&b, "a%d: &a%d {<<: [*a%d, *a%d]}\n", i, i, i-1, i-1)
	}
	b.WriteString("http: *a29\n")
	type withAnchors struct {
		testConfig `yaml:",inline"`
	}
	_, err := config.Load[withAnchors](testOptions(fstest.MapFS{"config.yaml": file(b.String())}, nil))
	if !errors.Is(err, config.ErrSyntax) {
		t.Fatalf("error = %v, want ErrSyntax", err)
	}
	wantProblem(t, err, "too many values")
	if n := len(problems(t, err)); n > 101 {
		t.Errorf("%d problems, want at most 101", n)
	}
}

func TestLoadMergeKeys(t *testing.T) {
	t.Parallel()
	yaml := "defaults: &d\n  addr: \":7000\"\n  read_timeout: 5s\nother: &o\n  addr: \":7001\"\n  max_body: 2KiB\n" +
		"http:\n  <<: [*d, *o]\n  read_timeout: 9s\nlabels:\n  <<: {a: \"1\"}\n  b: \"2\"\n"
	type withAnchors struct {
		testConfig `yaml:",inline"`
		Defaults   map[string]string `yaml:"defaults"`
		Other      map[string]string `yaml:"other"`
	}
	got, err := config.Load[withAnchors](testOptions(fstest.MapFS{"config.yaml": file(yaml)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	h := got.Config.HTTP
	if h.Addr != ":7000" || h.ReadTimeout != 9*time.Second || h.MaxBody != 2*config.KiB {
		t.Errorf("http = %+v", h)
	}
	if !reflect.DeepEqual(got.Config.Labels, map[string]string{"a": "1", "b": "2"}) {
		t.Errorf("labels = %v", got.Config.Labels)
	}
}

func TestLoadCyclicAliases(t *testing.T) {
	t.Parallel()
	pad := strings.Repeat("# padding padding padding padding padding\n", 4000)
	type kids struct {
		Kids []kids `yaml:"kids"`
	}
	type withAny struct {
		testConfig `yaml:",inline"`
		M          map[string]any `yaml:"m"`
		Tree       kids           `yaml:"tree"`
	}
	for name, doc := range map[string]string{
		"self merge":        "m: &a\n  <<: *a\n" + pad,
		"self merge list":   "labels: &a\n  <<: [*a]\n  x: y\n",
		"mutual merge":      "labels: &a\n  <<: &b\n    <<: *a\n",
		"list in itself":    "m: {x: &a [*a]}\n",
		"recursive type":    "tree: &a {kids: [*a]}\n",
		"recursive type x2": "tree: &a {kids: [*a, *a]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load[withAny](testOptions(fstest.MapFS{"config.yaml": file(doc)}, nil))
			// The yaml library itself refuses the cycle inside an any value.
			if !errors.Is(err, config.ErrSyntax) && !errors.Is(err, config.ErrInvalidValue) {
				t.Fatalf("error = %v, want ErrSyntax or ErrInvalidValue", err)
			}
		})
	}
}

func TestLoadDeepNesting(t *testing.T) {
	t.Parallel()
	type kids struct {
		Kids []kids `yaml:"kids"`
	}
	type deep struct {
		Tree kids `yaml:"tree"`
	}
	doc := "tree: " + strings.Repeat("{kids: [", 150) + strings.Repeat("]}", 150) + "\n"
	_, err := config.Load[deep](testOptions(fstest.MapFS{"config.yaml": file(doc)}, nil))
	if !errors.Is(err, config.ErrSyntax) {
		t.Fatalf("error = %v, want ErrSyntax", err)
	}
	wantProblem(t, err, "nested too deeply")
	ok := "tree: " + strings.Repeat("{kids: [", 20) + strings.Repeat("]}", 20) + "\n"
	if _, err := config.Load[deep](testOptions(fstest.MapFS{"config.yaml": file(ok)}, nil)); err != nil {
		t.Fatalf("20 levels: %v", err)
	}
}

func TestLoadMergeIsShallow(t *testing.T) {
	t.Parallel()
	type inner struct {
		A string `yaml:"a"`
		B string `yaml:"b"`
	}
	type sect struct {
		S inner  `yaml:"s"`
		P *inner `yaml:"p"`
	}
	type full struct {
		Defs sect `yaml:"defs"`
		Top  sect `yaml:"top"`
	}
	doc := "defs: &d\n  s: {a: merged, b: merged}\n  p: {a: merged, b: merged}\n" +
		"top:\n  <<: *d\n  s: {a: own}\n  p: {a: own}\n"
	got, err := config.Load[full](testOptions(fstest.MapFS{"config.yaml": file(doc)}, nil))
	if err != nil {
		t.Fatal(err)
	}
	top := got.Config.Top
	if top.S != (inner{A: "own"}) || top.P == nil || *top.P != (inner{A: "own"}) {
		t.Errorf("top = %+v, want s and p replaced whole by the own keys", top)
	}
	// A shadowed merged value is never decoded, so its errors do not count.
	doc = "defs: &d {n: [not, an, int]}\ntop:\n  <<: *d\n  n: 1\n"
	type shadow struct {
		Defs map[string]any `yaml:"defs"`
		Top  map[string]int `yaml:"top"`
	}
	got2, err := config.Load[shadow](testOptions(fstest.MapFS{"config.yaml": file(doc)}, nil))
	if err != nil || got2.Config.Top["n"] != 1 {
		t.Fatalf("Top = %v, err = %v", got2, err)
	}
}

type validated struct {
	Port int    `yaml:"port" default:"80"`
	Mode string `yaml:"mode"`
}

func (v *validated) Validate() error {
	var errs []error
	if v.Port > 65535 {
		errs = append(errs, config.Problem{Key: "port", Msg: "must be at most 65535"})
	}
	if v.Mode == "bad" {
		errs = append(errs, errors.New("mode is bad"))
	}
	return errors.Join(errs...)
}

func TestLoadValidate(t *testing.T) {
	t.Parallel()
	e := env{"APP_PORT": "70000", "APP_MODE": "bad"}
	_, err := config.Load[validated](config.Options{Prefix: "APP", LookupEnv: e.lookup})
	ps := problems(t, err)
	if len(ps) != 2 {
		t.Fatalf("problems = %v", err)
	}
	if ps[0].Error() != "env APP_PORT: port: must be at most 65535" || ps[1].Error() != "mode is bad" {
		t.Errorf("problems = %q, %q", ps[0].Error(), ps[1].Error())
	}

	// Validate is not called while other problems exist.
	e["APP_PORT"] = "x"
	_, err = config.Load[validated](config.Options{Prefix: "APP", LookupEnv: e.lookup})
	if ps := problems(t, err); len(ps) != 1 || ps[0].Key != "port" {
		t.Errorf("problems = %v", err)
	}
}

type validatedSingle struct {
	A string `yaml:"a"`
}

func (validatedSingle) Validate() error {
	return &config.Error{Problems: []config.Problem{{Key: "a", Msg: "required"}}}
}

func TestLoadValidateError(t *testing.T) {
	t.Parallel()
	_, err := config.Load[validatedSingle](config.Options{})
	if err == nil || err.Error() != "config: default: a: required" {
		t.Errorf("error = %v", err)
	}
}

func TestLoadOSFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	secret := filepath.Join(dir, "secret")
	if err := os.WriteFile(path, []byte("db:\n  password: file:"+secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("pw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := config.Load[testConfig](config.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if got.Config.DB.Password.Value() != "pw" {
		t.Errorf("password = %q", got.Config.DB.Password.Value())
	}
	_, err = config.Load[testConfig](config.Options{Path: path, MaxFileSize: 4})
	if !errors.Is(err, config.ErrTooLarge) {
		t.Errorf("error = %v, want ErrTooLarge", err)
	}
	_, err = config.Load[testConfig](config.Options{Path: filepath.Join(dir, "missing.yaml")})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error = %v, want ErrNotExist", err)
	}
}

func TestSecretErrorsHideReferences(t *testing.T) {
	t.Parallel()
	const val = "hunter2"
	tests := []struct {
		name string
		e    env
	}{
		{name: "file path", e: env{"APP_DB_PASSWORD": "file:" + val}},
		{name: "file path via _FILE", e: env{"APP_DB_PASSWORD_FILE": val}},
		{name: "bad env name", e: env{"APP_DB_PASSWORD": "env:" + val + " x"}},
		{name: "unset env", e: env{"APP_DB_PASSWORD": "env:" + val}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load[testConfig](testOptions(fstest.MapFS{}, tt.e))
			if err == nil {
				t.Fatal("want an error")
			}
			if strings.Contains(err.Error(), val) {
				t.Errorf("error echoes the reference: %v", err)
			}
		})
	}
}

func TestLoadRefusesNonRegularFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	sub := filepath.Join(dir, "sec-dir-xyz")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("db:\n  password: file:"+sub+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := config.Load[testConfig](config.Options{Path: path})
	if err == nil || !errors.Is(err, config.ErrSecretUnavailable) || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("error = %v", err)
	}
	if strings.Contains(err.Error(), "sec-dir-xyz") {
		t.Errorf("error names the secret path: %v", err)
	}
}

func TestLoadAllowsNonRegularMainFile(t *testing.T) {
	t.Parallel()
	if _, err := config.Load[testConfig](config.Options{Path: os.DevNull}); err != nil {
		t.Errorf("Load from a device: %v", err)
	}
}

func TestLoadSecretReadErrorHidesCustomCause(t *testing.T) {
	t.Parallel()
	opts := testOptions(fstest.MapFS{"config.yaml": file("db:\n  password: file:/run/secret-xyz\n")}, env{})
	base := opts.ReadFile
	opts.ReadFile = func(name string) ([]byte, error) {
		if name == "config.yaml" {
			return base(name)
		}
		return nil, errors.New("backend failed for " + name)
	}
	_, err := config.Load[testConfig](opts)
	if err == nil || !errors.Is(err, config.ErrSecretUnavailable) {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(err.Error(), "secret-xyz") {
		t.Errorf("error names the secret path: %v", err)
	}
}

type pointers struct {
	N     *int                       `yaml:"n"`
	B     *bool                      `yaml:"b"`
	Raw   []byte                     `yaml:"raw"`
	Arr   [2]int                     `yaml:"arr"`
	Any   any                        `yaml:"any"`
	Inner *struct{ X int }           `yaml:"inner"`
	U     uint8                      `yaml:"u"`
	F     float32                    `yaml:"f"`
	Ports []uint16                   `yaml:"ports"`
	Waits map[string]config.Duration `yaml:"waits"`
}

func TestLoadTypes(t *testing.T) {
	t.Parallel()
	yaml := "n: 3\nraw: hello\narr: [1, 2]\nany: {k: [1, two]}\ninner:\n  x: 5\nf: 1.5\nwaits: {a: 1m}\n"
	e := env{"APP_B": "true", "APP_U": "200", "APP_PORTS": "80, 443,"}
	got, err := config.Load[pointers](testOptions(fstest.MapFS{"config.yaml": file(yaml)}, e))
	if err != nil {
		t.Fatal(err)
	}
	c := got.Config
	if *c.N != 3 || !*c.B || string(c.Raw) != "hello" || c.Arr != [2]int{1, 2} || c.Inner.X != 5 || c.U != 200 ||
		c.F != 1.5 || !reflect.DeepEqual(c.Ports, []uint16{80, 443}) || c.Waits["a"] != config.Duration(time.Minute) {
		t.Errorf("config = %+v", c)
	}
	if !reflect.DeepEqual(c.Any, map[string]any{"k": []any{1, "two"}}) {
		t.Errorf("any = %#v", c.Any)
	}
	for _, bad := range []string{"arr: [1, 2, 3]\n", "inner:\n  y: 1\n", "u: 300\n", "any: !!binary x\n", "n: [1]\n", "waits: [1]\n"} {
		if _, err := config.Load[pointers](testOptions(fstest.MapFS{"config.yaml": file(bad)}, nil)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestLoadSchemaErrors(t *testing.T) {
	t.Parallel()
	type dupEnv struct {
		A string `yaml:"a_b"`
		B struct {
			C string `yaml:"b"`
		} `yaml:"a"`
	}
	type secretFileClash struct {
		P  config.Secret `yaml:"p"`
		PF string        `yaml:"p_file"`
	}
	type badDefault struct {
		N int `yaml:"n" default:"x"`
	}
	type secretDefault struct {
		S config.Secret `yaml:"s" default:"x"`
	}
	type envOnList struct {
		R []route `yaml:"r" env:"R"`
	}
	type defaultOnList struct {
		R []route `yaml:"r" default:"x"`
	}
	type badInline struct {
		S string `yaml:",inline"`
	}
	type dotted struct {
		S string `yaml:"a.b"`
	}
	type badEnvName struct {
		S string `yaml:"ß"`
	}
	type groupDefault struct {
		G struct{} `yaml:"g" default:"x"`
	}
	type groupEnv struct {
		G struct{} `yaml:"g" env:"X"`
	}
	type dupKey struct {
		A string `yaml:"a"`
		B string `yaml:"a"`
	}
	cases := []struct {
		name string
		load func() error
	}{
		{"not a struct", func() error { _, err := config.Load[int](config.Options{}); return err }},
		{"pointer", func() error { _, err := config.Load[*testConfig](config.Options{}); return err }},
		{"duplicate variable", func() error { _, err := config.Load[dupEnv](config.Options{Prefix: "APP"}); return err }},
		{"secret _FILE clash", func() error { _, err := config.Load[secretFileClash](config.Options{Prefix: "APP"}); return err }},
		{"bad default", func() error { _, err := config.Load[badDefault](config.Options{}); return err }},
		{"secret default", func() error { _, err := config.Load[secretDefault](config.Options{}); return err }},
		{"env tag on list", func() error { _, err := config.Load[envOnList](config.Options{}); return err }},
		{"default on list", func() error { _, err := config.Load[defaultOnList](config.Options{}); return err }},
		{"inline string", func() error { _, err := config.Load[badInline](config.Options{}); return err }},
		{"dotted key", func() error { _, err := config.Load[dotted](config.Options{}); return err }},
		{"bad variable name", func() error { _, err := config.Load[badEnvName](config.Options{Prefix: "APP"}); return err }},
		{"group default", func() error { _, err := config.Load[groupDefault](config.Options{}); return err }},
		{"group env", func() error { _, err := config.Load[groupEnv](config.Options{}); return err }},
		{"duplicate key", func() error { _, err := config.Load[dupKey](config.Options{}); return err }},
		{"bad prefix", func() error { _, err := config.Load[testConfig](config.Options{Prefix: "A-B"}); return err }},
		{"fields", func() error { _, err := config.Fields[dupKey](""); return err }},
		{"example", func() error { _, err := config.ExampleYAML[dupKey](); return err }},
		{"env docs", func() error { _, err := config.EnvDocs[dupKey]("APP"); return err }},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.load()
			if !errors.Is(err, config.ErrSchema) {
				t.Errorf("error = %v, want ErrSchema", err)
			}
			if _, ok := errors.AsType[*config.Error](err); ok {
				t.Errorf("schema error is a *config.Error")
			}
		})
	}
}

func TestFields(t *testing.T) {
	t.Parallel()
	fields, err := config.Fields[testConfig]("APP")
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]config.Field{}
	var keys []string
	for _, f := range fields {
		byKey[f.Key] = f
		keys = append(keys, f.Key)
	}
	wantKeys := []string{
		"name", "debug", "tags", "labels", "http.addr", "http.read_timeout", "http.max_body",
		"db.url", "db.password", "db.pool", "routes", "ratio", "retention", "bind",
	}
	if !reflect.DeepEqual(keys, wantKeys) {
		t.Errorf("keys = %v", keys)
	}
	checks := []struct {
		key, env, typ, def string
		secret             bool
	}{
		{"http.addr", "APP_HTTP_ADDR", "string", ":8080", false},
		{"http.read_timeout", "APP_HTTP_READ_TIMEOUT", "duration", "30s", false},
		{"http.max_body", "APP_HTTP_MAX_BODY", "byte size", "1MiB", false},
		{"db.password", "APP_DB_PASSWORD", "secret", "", true},
		{"tags", "APP_TAGS", "list of string", "", false},
		{"labels", "APP_LABELS", "map of string", "", false},
		{"routes", "", "list of object", "", false},
		{"ratio", "APP_RATIO", "number", "", false},
		{"bind", "APP_BIND_ADDR", "netip.Addr", "", false},
		{"debug", "APP_DEBUG", "boolean", "", false},
		{"db.pool", "APP_DB_POOL", "integer", "4", false},
	}
	for _, c := range checks {
		f := byKey[c.key]
		if f.Env != c.env || f.Type != c.typ || f.Default != c.def || f.Secret != c.secret {
			t.Errorf("%s = %+v", c.key, f)
		}
	}
	none, err := config.Fields[testConfig]("")
	if err != nil || none[0].Env != "" {
		t.Errorf("no prefix: %+v, %v", none[0], err)
	}
}

func TestProblem(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		p    config.Problem
		want string
	}{
		{"all parts", config.Problem{Source: config.Source{Layer: config.LayerFile, Name: "c.yaml", Line: 3}, Key: "a", Msg: "bad"}, "file c.yaml:3: a: bad"},
		{"no source", config.Problem{Key: "a", Msg: "bad"}, "a: bad"},
		{"message from Err", config.Problem{Err: fs.ErrNotExist}, "file does not exist"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.p.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
	if !errors.Is(config.Problem{Err: fs.ErrNotExist}, fs.ErrNotExist) {
		t.Error("Problem does not unwrap")
	}
}

func TestSourceString(t *testing.T) {
	t.Parallel()
	tests := []struct {
		s    config.Source
		want string
	}{
		{config.Source{}, ""},
		{config.Source{Layer: config.LayerDefault}, "default"},
		{config.Source{Layer: config.LayerEnv, Name: "APP_X"}, "env APP_X"},
		{config.Source{Layer: config.LayerDotenv, Name: "APP_X", Line: 4}, "dotenv APP_X (line 4)"},
		{config.Source{Layer: config.LayerFile, Name: "c.yaml", Line: 2}, "file c.yaml:2"},
		{config.Source{Layer: config.LayerFlag, Name: "--a"}, "flag --a"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()
			if got := tt.s.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}
