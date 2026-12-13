package config_test

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/config"
)

// env is a fake environment.
type env map[string]string

func (e env) lookup(name string) (string, bool) {
	v, ok := e[name]
	return v, ok
}

func (e env) environ() []string {
	out := make([]string, 0, len(e))
	for k, v := range e {
		out = append(out, k+"="+v)
	}
	return out
}

type httpConfig struct {
	Addr        string          `yaml:"addr" default:":8080" desc:"Address to listen on."`
	ReadTimeout time.Duration   `yaml:"read_timeout" default:"30s" desc:"Longest time to read a request."`
	MaxBody     config.ByteSize `yaml:"max_body" default:"1MiB" desc:"Largest accepted request body."`
}

type dbConfig struct {
	URL      string        `yaml:"url" desc:"Database URL."`
	Password config.Secret `yaml:"password" desc:"Database password."`
	Pool     int           `yaml:"pool" default:"4" desc:"Connection pool size."`
}

type route struct {
	Path     string        `yaml:"path"`
	Token    config.Secret `yaml:"token"`
	Backends []string      `yaml:"backends"`
}

type testConfig struct {
	Name      string            `yaml:"name" default:"demo" desc:"Service name."`
	Debug     bool              `yaml:"debug" desc:"Verbose logging."`
	Tags      []string          `yaml:"tags" desc:"Free-form labels."`
	Labels    map[string]string `yaml:"labels" desc:"Key/value labels."`
	HTTP      httpConfig        `yaml:"http" desc:"HTTP server."`
	DB        dbConfig          `yaml:"db" desc:"Database."`
	Routes    []route           `yaml:"routes" desc:"Proxy routes."`
	Ratio     *float64          `yaml:"ratio" desc:"Sampling ratio."`
	Retention config.Duration   `yaml:"retention" default:"7d" desc:"How long to keep data."`
	Bind      netip.Addr        `yaml:"bind" env:"BIND_ADDR" desc:"Address to bind outgoing connections to."`
	Hidden    string            `yaml:"-"`
}

// testOptions returns options reading files from fsys and variables from e,
// with prefix APP and the YAML file config.yaml.
func testOptions(fsys fstest.MapFS, e env) config.Options {
	return config.Options{
		Path:      "config.yaml",
		Prefix:    "APP",
		LookupEnv: e.lookup,
		Environ:   e.environ,
		ReadFile:  fsys.ReadFile,
	}
}

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

// problems returns the problems of a Load error, failing the test when err
// is not an *config.Error.
func problems(tb testing.TB, err error) []config.Problem {
	tb.Helper()
	ce, ok := errors.AsType[*config.Error](err)
	if !ok {
		tb.Fatalf("error = %v (%T), want *config.Error", err, err)
	}
	return ce.Problems
}

// wantProblem fails unless one problem's text contains want.
func wantProblem(tb testing.TB, err error, want string) {
	tb.Helper()
	var texts []string
	for _, p := range problems(tb, err) {
		if strings.Contains(p.Error(), want) {
			return
		}
		texts = append(texts, p.Error())
	}
	tb.Fatalf("no problem contains %q; problems:\n%s", want, strings.Join(texts, "\n"))
}
