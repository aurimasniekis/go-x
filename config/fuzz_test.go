package config_test

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/config"
)

func FuzzLoad(f *testing.F) {
	for _, seed := range []string{
		"", "name: x\n", "http:\n  addr: \":1\"\n  read_timeout: 5s\n", "routes:\n  - path: /a\n    token: env:T\n",
		"a: &a {b: *a}\n", "m: &a\n  <<: *a\n", "m: &a\n  <<: [*a]\n  x: 1\n", "a: &a [*a]\n", "a: &a {k: [*a]}\n", "http:\n  <<: [{addr: x}]\n", "tags: [a, b]\nlabels: {a: b}\n", "---\n---\n", "name: [\n",
		"db:\n  password: file:x\n", "ratio: .inf\n", "? [a]\n: b\n", "bind: ::1\n", "x: !!binary aGk=\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fsys := fstest.MapFS{"config.yaml": {Data: data}}
		got, err := config.Load[testConfig](testOptions(fsys, env{"T": "t"}))
		if err == nil {
			if got == nil || got.File != "config.yaml" {
				t.Fatalf("Load = %v, nil", got)
			}
			return
		}
		ce, ok := errors.AsType[*config.Error](err)
		if !ok || len(ce.Problems) == 0 {
			t.Fatalf("error %v (%T) is not a *config.Error with problems", err, err)
		}
	})
}

// dotenvQuote writes v as a double-quoted .env value.
func dotenvQuote(v string) string {
	r := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "$", "\\$", "\n", "\\n", "\r", "\\r", "\t", "\\t")
	return "\"" + r.Replace(v) + "\""
}

func FuzzParseDotenv(f *testing.F) {
	for _, seed := range []string{"A=1\n", "export B='x'\n", "C=\"a\\nb\" # c\n", "D=\"multi\nline\"\n", "# c\nE=x #y\n", "\xef\xbb\xbfF=1\r\n"} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		vars, err := config.ParseDotenv(data)
		if err != nil {
			if !errors.Is(err, config.ErrSyntax) {
				t.Fatalf("error %v does not match ErrSyntax", err)
			}
			return
		}
		var b strings.Builder
		for _, v := range vars {
			b.WriteString(v.Name + "=" + dotenvQuote(v.Value) + "\n")
		}
		back, err := config.ParseDotenv([]byte(b.String()))
		if err != nil {
			t.Fatalf("re-parse of %q: %v", b.String(), err)
		}
		if len(back) != len(vars) {
			t.Fatalf("re-parse gives %d vars, want %d", len(back), len(vars))
		}
		for i := range vars {
			if back[i].Name != vars[i].Name || back[i].Value != vars[i].Value {
				t.Fatalf("var %d: %q=%q, want %q=%q", i, back[i].Name, back[i].Value, vars[i].Name, vars[i].Value)
			}
		}
	})
}

func FuzzParseByteSize(f *testing.F) {
	for _, seed := range []string{"0", "512", "1.5KiB", "10 GB", "8EiB", "0.001KB", "1e3", "-1KiB", "-9223372036854775808"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		b, err := config.ParseByteSize(s)
		if err != nil {
			if !errors.Is(err, config.ErrInvalidValue) {
				t.Fatalf("error %v does not match ErrInvalidValue", err)
			}
			return
		}
		back, err := config.ParseByteSize(b.String())
		if err != nil || back != b {
			t.Fatalf("round trip of %q via %q = %d, %v", s, b.String(), int64(back), err)
		}
	})
}

func FuzzParseDuration(f *testing.F) {
	for _, seed := range []string{"0", "30s", "1d12h", "-7d", "1.5h", "106751d23h47m16s", "+1us", "-+1s", "--1s", "-1d-1s"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		d, err := config.ParseDuration(s)
		if err != nil {
			if !errors.Is(err, config.ErrInvalidValue) {
				t.Fatalf("error %v does not match ErrInvalidValue", err)
			}
			return
		}
		back, err := config.ParseDuration(d.String())
		if err != nil || back != d {
			t.Fatalf("round trip of %q via %q = %v, %v", s, d.String(), back, err)
		}
	})
}
