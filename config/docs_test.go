package config_test

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/config"
)

var update = flag.Bool("update", false, "rewrite golden files")

// golden compares got with testdata/name, rewriting it with -update.
func golden(tb testing.TB, name string, got []byte) {
	tb.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			tb.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		tb.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		tb.Errorf("%s differs; got:\n%s", name, got)
	}
}

func TestExampleYAML(t *testing.T) {
	t.Parallel()
	got, err := config.ExampleYAML[testConfig]()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "example.yaml.golden", got)

	// Loading the example gives the defaults back.
	fromExample, err := config.Load[testConfig](config.Options{Path: "x.yaml", ReadFile: fstest.MapFS{"x.yaml": {Data: got}}.ReadFile})
	if err != nil {
		t.Fatalf("example does not load: %v", err)
	}
	defaults, err := config.Load[testConfig](config.Options{})
	if err != nil {
		t.Fatal(err)
	}
	a, b := fromExample.Config, defaults.Config
	a.Tags, a.Labels, a.Routes = nil, nil, nil // [] and {} load as empty, not nil
	if !reflect.DeepEqual(a, b) {
		t.Errorf("example loads as\n%+v\nwant\n%+v", a, b)
	}
}

type exampleValues struct {
	Multi  string            `yaml:"multi" default:"a\nb"`
	Quoted string            `yaml:"quoted" default:"yes"`
	List   []int             `yaml:"list" default:"1,2"`
	Map    map[string]string `yaml:"map" default:"k=v"`
	Empty  struct{}          `yaml:"empty" desc:"An empty group.\nSecond line."`
	Ptr    *int              `yaml:"ptr"`
	Dur    *config.Duration  `yaml:"dur" default:"90m"`
}

func TestExampleYAMLValues(t *testing.T) {
	t.Parallel()
	got, err := config.ExampleYAML[exampleValues]()
	if err != nil {
		t.Fatal(err)
	}
	want := "multi: \"a\\nb\"\n\nquoted: \"yes\"\n\nlist: [1, 2]\n\nmap: {k: v}\n\n# An empty group.\n# Second line.\nempty: {}\n\nptr: null\n\ndur: 1h30m\n"
	if string(got) != want {
		t.Errorf("ExampleYAML =\n%s\nwant\n%s", got, want)
	}
	loaded, err := config.Load[exampleValues](config.Options{Path: "x", ReadFile: fstest.MapFS{"x": {Data: got}}.ReadFile})
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Config.Multi != "a\nb" || loaded.Config.Quoted != "yes" {
		t.Errorf("loaded = %+v", loaded.Config)
	}
}

func TestEnvDocs(t *testing.T) {
	t.Parallel()
	got, err := config.EnvDocs[testConfig]("APP")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "env.md.golden", []byte(got))
	if _, err := config.EnvDocs[testConfig](""); err == nil {
		t.Error("EnvDocs with no prefix: no error")
	}
	type odd struct {
		A string "yaml:\"a\" default:\"x`y\" desc:\"one | two\\nthree\""
	}
	got, err = config.EnvDocs[odd]("P")
	if err != nil {
		t.Fatal(err)
	}
	want := "| Variable | Key | Type | Default | Description |\n| -------- | --- | ---- | ------- | ----------- |\n" +
		"| `P_A` | `a` | string | `` x`y `` | one \\| two three |\n"
	if got != want {
		t.Errorf("EnvDocs =\n%s\nwant\n%s", got, want)
	}
	if _, err := config.EnvDocs[int]("P"); !errors.Is(err, config.ErrSchema) {
		t.Errorf("EnvDocs[int] error = %v", err)
	}
}
