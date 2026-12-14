package config_test

import (
	"errors"
	"flag"
	"fmt"
	"strings"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/config"
)

// Server is the configuration of an example service. Keys come from the
// yaml tags, defaults from the default tags (environment syntax) and
// documentation from the desc tags.
type Server struct {
	Name string `yaml:"name" default:"api" desc:"Service name."`
	HTTP struct {
		Addr    string          `yaml:"addr" default:":8080" desc:"Address to listen on."`
		Timeout time.Duration   `yaml:"timeout" default:"30s" desc:"Request timeout."`
		MaxBody config.ByteSize `yaml:"max_body" default:"1MiB" desc:"Largest request body."`
	} `yaml:"http" desc:"HTTP server."`
	DB struct {
		URL      string        `yaml:"url" desc:"Database URL."`
		Password config.Secret `yaml:"password" desc:"Database password."`
	} `yaml:"db" desc:"Database."`
}

// Load reads defaults, then a YAML file, then APP_* variables. Here the
// file and the environment are fakes; leave ReadFile and LookupEnv nil to
// use the real ones. Sources says where each value came from.
func Example() {
	files := fstest.MapFS{
		"config.yaml": {Data: []byte("http:\n  addr: \":9000\"\ndb:\n  url: postgres://db.example.com/app\n  password: file:secrets/db\n")},
		"secrets/db":  {Data: []byte("s3cret\n")},
	}
	vars := map[string]string{"APP_HTTP_TIMEOUT": "1m"}
	loaded, err := config.Load[Server](config.Options{
		Path:      "config.yaml",
		Prefix:    "APP",
		ReadFile:  files.ReadFile,
		LookupEnv: func(name string) (string, bool) { v, ok := vars[name]; return v, ok },
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	c := loaded.Config
	fmt.Println(c.Name, c.HTTP.Addr, c.HTTP.Timeout, c.HTTP.MaxBody)
	fmt.Println("password:", c.DB.Password, len(c.DB.Password.Value()), "bytes")
	for _, key := range []string{"name", "http.addr", "http.timeout", "db.password"} {
		fmt.Printf("%s from %s\n", key, loaded.Sources[key])
	}
	// Output:
	// api :9000 1m0s 1MiB
	// password: [REDACTED] 6 bytes
	// name from default
	// http.addr from file config.yaml:2
	// http.timeout from env APP_HTTP_TIMEOUT
	// db.password from file config.yaml:5
}

// Every problem is reported at once, each with its source and key. A secret
// written inline in the file is refused; errors.Is finds the sentinel.
func Example_errors() {
	files := fstest.MapFS{"config.yaml": {Data: []byte("http:\n  adr: \":9000\"\n  timeout: 30\ndb:\n  password: hunter2\n")}}
	_, err := config.Load[Server](config.Options{Path: "config.yaml", ReadFile: files.ReadFile})
	fmt.Println(err)
	fmt.Println(errors.Is(err, config.ErrUnknownKey), errors.Is(err, config.ErrInlineSecret))
	// Output:
	// config: 3 problems:
	//   - file config.yaml:2: http.adr: unknown key
	//   - file config.yaml:3: http.timeout: invalid duration "30": use a number with a unit, like 30s, 5m, 2h or 7d
	//   - file config.yaml:5: db.password: a secret must not be written in the file; use file:<path> or env:<NAME>
	// true true
}

// A secret can come from NAME_FILE (a file, as with Docker or Kubernetes
// secrets), from NAME itself, or from a reference to another variable.
func Example_secrets() {
	files := fstest.MapFS{"run/db-password": {Data: []byte("from-file\n")}}
	vars := map[string]string{"APP_DB_PASSWORD_FILE": "run/db-password"}
	loaded, err := config.Load[Server](config.Options{
		Prefix:    "APP",
		ReadFile:  files.ReadFile,
		LookupEnv: func(name string) (string, bool) { v, ok := vars[name]; return v, ok },
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	pw := loaded.Config.DB.Password
	fmt.Println(pw, pw.Value(), loaded.Sources["db.password"])
	// Output: [REDACTED] from-file env APP_DB_PASSWORD_FILE
}

// RegisterFlags adds one flag per key; pass the map it returns as
// Options.Flags, the highest layer.
func ExampleRegisterFlags() {
	fs := flag.NewFlagSet("api", flag.ContinueOnError)
	flags, err := config.RegisterFlags[Server](fs, "APP")
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := fs.Parse([]string{"-http.addr", ":7000"}); err != nil {
		fmt.Println(err)
		return
	}
	loaded, err := config.Load[Server](config.Options{Flags: flags})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(loaded.Config.HTTP.Addr, loaded.Sources["http.addr"])
	fmt.Println(fs.Lookup("http.addr").Usage)
	// Output:
	// :7000 flag --http.addr
	// Address to listen on. (default :8080) [$APP_HTTP_ADDR]
}

// ExampleYAML writes a commented example file with the defaults; secrets are
// left as commented-out references.
func ExampleExampleYAML() {
	out, err := config.ExampleYAML[Server]()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(out))
	// Output:
	// # Service name.
	// name: api
	//
	// # HTTP server.
	// http:
	//   # Address to listen on.
	//   addr: :8080
	//   # Request timeout.
	//   timeout: 30s
	//   # Largest request body.
	//   max_body: 1MiB
	//
	// # Database.
	// db:
	//   # Database URL.
	//   url: ""
	//   # Database password.
	//   # password: file:/path/to/password
}

// EnvDocs documents the environment variables as a Markdown table.
func ExampleEnvDocs() {
	out, err := config.EnvDocs[Server]("APP")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(out)
	// Output:
	// | Variable | Key | Type | Default | Description |
	// | -------- | --- | ---- | ------- | ----------- |
	// | `APP_NAME` | `name` | string | `api` | Service name. |
	// | `APP_HTTP_ADDR` | `http.addr` | string | `:8080` | Address to listen on. |
	// | `APP_HTTP_TIMEOUT` | `http.timeout` | duration | `30s` | Request timeout. |
	// | `APP_HTTP_MAX_BODY` | `http.max_body` | byte size | `1MiB` | Largest request body. |
	// | `APP_DB_URL` | `db.url` | string |  | Database URL. |
	// | `APP_DB_PASSWORD`, `APP_DB_PASSWORD_FILE` | `db.password` | secret |  | Database password. |
}

// ParseDotenv reads a .env file without touching the process environment.
// Options.Dotenv uses it to add a file as a lower-precedence environment.
func ExampleParseDotenv() {
	vars, err := config.ParseDotenv([]byte("# local settings\nexport APP_NAME=dev\nAPP_GREETING=\"hello\\nworld\"\nAPP_RAW='$NOT_EXPANDED' # comment\n"))
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, v := range vars {
		fmt.Printf("%d %s=%q\n", v.Line, v.Name, v.Value)
	}
	// Output:
	// 2 APP_NAME="dev"
	// 3 APP_GREETING="hello\nworld"
	// 4 APP_RAW="$NOT_EXPANDED"
}

// ByteSize reads decimal (KB, MB) and binary (KiB, MiB) units.
func ExampleParseByteSize() {
	for _, s := range []string{"512", "64KB", "1.5MiB"} {
		b, err := config.ParseByteSize(s)
		fmt.Println(int64(b), b, err)
	}
	// Output:
	// 512 512B <nil>
	// 64000 64KB <nil>
	// 1572864 1536KiB <nil>
}

// Duration adds whole days to the time.ParseDuration syntax.
func ExampleParseDuration() {
	d, err := config.ParseDuration("1d12h")
	fmt.Println(d, time.Duration(d).Hours(), err)
	// Output: 36h 36 <nil>
}

// A Secret prints as [REDACTED] everywhere; Value returns the value.
func ExampleSecret() {
	s := config.NewSecret("token-value")
	fmt.Printf("%v %s %q %+v\n", s, s, s, struct{ Token config.Secret }{s})
	fmt.Println(s.Equal("token-value"), len(s.Value()))
	// Output:
	// [REDACTED] [REDACTED] [REDACTED] {Token:[REDACTED]}
	// true 11
}

// Defaults built in code replace default tags where they set a value, and
// StrictEnv refuses misspelled variables. AllowEnv names variables the
// program uses itself; ExcludeEnvPrefixes ignores another program's.
func ExampleOptions_strictEnv() {
	environ := []string{"APP_NAME=prod", "APP_CONFIG=/etc/app.yaml", "APP_AGENT_TOKEN=x", "APP_NAEM=typo"}
	lookup := func(name string) (string, bool) {
		for _, kv := range environ {
			if k, v, _ := strings.Cut(kv, "="); k == name {
				return v, true
			}
		}
		return "", false
	}
	_, err := config.Load[Server](config.Options{
		Defaults:           func() Server { return Server{Name: "from-code"} },
		Prefix:             "APP",
		StrictEnv:          true,
		AllowEnv:           []string{"APP_CONFIG"},
		ExcludeEnvPrefixes: []string{"APP_AGENT_"},
		LookupEnv:          lookup,
		Environ:            func() []string { return environ },
	})
	fmt.Println(err)
	fmt.Println(errors.Is(err, config.ErrUnknownKey))
	// Output:
	// config: env APP_NAEM: unknown variable
	// true
}
