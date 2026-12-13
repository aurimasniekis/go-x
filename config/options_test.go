package config_test

import (
	"errors"
	"maps"
	"reflect"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/config"
)

func TestLoadDefaultsFunc(t *testing.T) {
	t.Parallel()
	defaults := func() testConfig {
		c := testConfig{Name: "from-code", Tags: []string{"a"}}
		c.HTTP.Addr = ":1234"
		return c
	}
	files := fstest.MapFS{"c.yaml": {Data: []byte("name: from-file\n")}}
	e := env{"APP_HTTP_ADDR": ":9999"}
	tests := []struct {
		name     string
		opts     config.Options
		wantName string
		wantAddr string
		wantSrc  config.Layer
		wantRead string
	}{
		{"code only", config.Options{Defaults: defaults}, "from-code", ":1234", config.LayerDefault, "30s"},
		{"file over code", config.Options{Defaults: defaults, Path: "c.yaml", ReadFile: files.ReadFile}, "from-file", ":1234", config.LayerDefault, "30s"},
		{"env over code", config.Options{Defaults: defaults, Prefix: "APP", LookupEnv: e.lookup}, "from-code", ":9999", config.LayerEnv, "30s"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := config.Load[testConfig](tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if got.Config.Name != tc.wantName || got.Config.HTTP.Addr != tc.wantAddr {
				t.Errorf("Name, Addr = %q, %q", got.Config.Name, got.Config.HTTP.Addr)
			}
			if got.Sources["http.addr"].Layer != tc.wantSrc {
				t.Errorf("source = %v", got.Sources["http.addr"])
			}
			// A tag default fills what the function left zero.
			if got.Config.HTTP.ReadTimeout.String() != tc.wantRead {
				t.Errorf("ReadTimeout = %v", got.Config.HTTP.ReadTimeout)
			}
			if !reflect.DeepEqual(got.Config.Tags, []string{"a"}) {
				t.Errorf("Tags = %v", got.Config.Tags)
			}
		})
	}
}

func TestLoadDefaultsFuncWrongType(t *testing.T) {
	t.Parallel()
	var nilFn func() testConfig
	for name, d := range map[string]any{
		"wrong type": func() int { return 1 },
		"not a func": testConfig{},
		"nil func":   nilFn,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load[testConfig](config.Options{Defaults: d})
			if !errors.Is(err, config.ErrSchema) {
				t.Errorf("error = %v, want ErrSchema", err)
			}
		})
	}
}

func TestLoadStrictEnv(t *testing.T) {
	t.Parallel()
	base := env{"APP_NAME": "x", "APP_TYPO": "1"}
	tests := []struct {
		name        string
		extra       env
		dotenv      string
		allow       []string
		exclude     []string
		strict      bool
		wantProblem string
		wantUnknown []string
	}{
		{name: "refused", strict: true, wantProblem: "env APP_TYPO: unknown variable", wantUnknown: []string{"APP_TYPO"}},
		{name: "reported only", wantUnknown: []string{"APP_TYPO"}},
		{name: "allowed", strict: true, allow: []string{"APP_TYPO"}},
		{name: "excluded", strict: true, exclude: []string{"APP_TY"}},
		{name: "empty exclude ignored", strict: true, exclude: []string{""}, wantProblem: "env APP_TYPO: unknown variable", wantUnknown: []string{"APP_TYPO"}},
		{name: "other prefix", strict: true, allow: []string{"APP_TYPO"}, extra: env{"OTHER_X": "1"}},
		{name: "known secret file variable", strict: true, allow: []string{"APP_TYPO"}, extra: env{"APP_DB_PASSWORD_FILE": ""}},
		{name: "dotenv", strict: true, allow: []string{"APP_TYPO"}, dotenv: "APP_NAME=y\nAPP_OOPS=1\n", wantProblem: "dotenv APP_OOPS (line 2): unknown variable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := env{}
			maps.Copy(e, base)
			maps.Copy(e, tc.extra)
			opts := config.Options{
				Prefix: "APP", LookupEnv: e.lookup, Environ: e.environ,
				StrictEnv: tc.strict, AllowEnv: tc.allow, ExcludeEnvPrefixes: tc.exclude,
			}
			if tc.dotenv != "" {
				opts.Dotenv = ".env"
				opts.ReadFile = fstest.MapFS{".env": {Data: []byte(tc.dotenv)}}.ReadFile
			}
			got, err := config.Load[testConfig](opts)
			if tc.strict && tc.wantProblem != "" {
				if !errors.Is(err, config.ErrUnknownKey) {
					t.Fatalf("error = %v, want ErrUnknownKey", err)
				}
				wantProblem(t, err, tc.wantProblem)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.UnknownEnv, tc.wantUnknown) {
				t.Errorf("UnknownEnv = %v, want %v", got.UnknownEnv, tc.wantUnknown)
			}
		})
	}
}

func TestLoadStrictEnvMessage(t *testing.T) {
	t.Parallel()
	e := env{"APP_TYPO": "secret-value"}
	_, err := config.Load[testConfig](config.Options{Prefix: "APP", LookupEnv: e.lookup, Environ: e.environ, StrictEnv: true})
	wantProblem(t, err, "env APP_TYPO: unknown variable")
}

func TestLoadListValues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  string
		want []string
	}{
		{"plain", "a,b,c", []string{"a", "b", "c"}},
		{"trimmed", " a , b ,c ", []string{"a", "b", "c"}},
		{"empty items dropped", "a,,b, ,", []string{"a", "b"}},
		{"single", "a", []string{"a"}},
		{"only separators", ",,", nil},
		{"inner spaces kept", "a b,c", []string{"a b", "c"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := env{"APP_TAGS": tc.raw}
			got, err := config.Load[testConfig](config.Options{Prefix: "APP", LookupEnv: e.lookup})
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Config.Tags) != len(tc.want) || (len(tc.want) > 0 && !reflect.DeepEqual(got.Config.Tags, tc.want)) {
				t.Errorf("Tags = %#v, want %#v", got.Config.Tags, tc.want)
			}
		})
	}
}
