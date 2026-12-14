# config

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/config.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/config)

Typed configuration for services: defaults from struct tags, then a
strictly decoded YAML file, then environment variables, then flags. It
reports where every value came from, collects every problem into one
error, keeps secrets out of files and logs, and generates an example YAML
file and environment documentation from the same struct. Depends on
`go.yaml.in/yaml/v3`.

## Install

```sh
go get github.com/aurimasniekis/go-x/config@latest
```

## Usage

Describe the configuration as a struct:

```go
type Config struct {
    HTTP struct {
        Addr    string          `yaml:"addr" default:":8080" desc:"Address to listen on."`
        Timeout time.Duration   `yaml:"timeout" default:"30s" desc:"Request timeout."`
        MaxBody config.ByteSize `yaml:"max_body" default:"1MiB" desc:"Largest request body."`
    } `yaml:"http"`
    DB struct {
        URL      string        `yaml:"url" desc:"Database URL."`
        Password config.Secret `yaml:"password" desc:"Database password."`
    } `yaml:"db"`
}
```

Load it, with flags on top:

```go
flags, err := config.RegisterFlags[Config](flag.CommandLine, "APP")
if err != nil {
    return err
}
configPath := flag.String("config", "config.yaml", "configuration file")
flag.Parse()

loaded, err := config.Load[Config](config.Options{
    Path:         *configPath,
    FileOptional: true,
    Prefix:       "APP",   // APP_HTTP_ADDR, APP_DB_PASSWORD, APP_DB_PASSWORD_FILE, ...
    Dotenv:       ".env",  // optional, below the real environment
    Flags:        flags,   // -http.addr=:9000
})
if err != nil {
    return err // every problem, with file:line or variable name
}
for _, name := range loaded.UnknownEnv {
    logger.Warn("unknown variable", "name", name) // likely a typo
}
cfg := loaded.Config
```

A YAML file for it; the secret is a reference, never the value:

```yaml
http:
  addr: ":9000"
  timeout: 1m
db:
  url: postgres://db.example.com/app
  password: file:/run/secrets/db-password
```

## Behavior

- **Layers**: defaults (default tags, environment syntax), the YAML file,
  the environment (the real one over the .env file; an empty value counts
  as unset), flags. Lists and maps are replaced, not merged.
  `Loaded.Sources` says which layer set each key: `file config.yaml:3`,
  `env APP_HTTP_ADDR`, `flag --http.addr`, `default`.
- **Strict YAML**: unknown keys, duplicate keys, wrong types, a second
  document and files over 1 MiB (`Options.MaxFileSize`) are errors.
  Anchors, aliases and merge keys work; expansion is bounded.
- **Code defaults**: `Options.Defaults` (a `func() T`) is the base value;
  `default` tags fill only its zero fields.
- **Strict environment**: `StrictEnv` turns unknown prefixed variables into
  `ErrUnknownKey` problems; `AllowEnv` names exceptions and
  `ExcludeEnvPrefixes` ignores another program's variables.
- **Environment names**: the prefix plus the dotted key upper-cased, dots
  and dashes as underscores (`http.max_body` under `APP` is
  `APP_HTTP_MAX_BODY`). An `env:"NAME"` tag renames the part after the
  prefix, `env:"-"` removes the variable. Lists are comma-separated (items trimmed,
  empty items dropped), maps `k=v,k2=v2`.
- **Secrets**: a `Secret` prints as `[REDACTED]` through every `fmt`
  verb, `slog`, JSON and YAML. It is set from `NAME`, `NAME_FILE`, or a
  reference `file:<path>` / `env:<NAME>`; the YAML file accepts only
  references, flags none.
- **Types**: strings, booleans, integers, floats, lists, maps, pointers,
  any `encoding.TextUnmarshaler` (`netip.Addr`, `slog.Level`, ...),
  `time.Duration` and `Duration` (`30s`, `1h30m`, `7d`), `ByteSize`
  (`512`, `64KB`, `1.5MiB`). Lists of structs are YAML-only.
- **Errors**: `Load` returns one `*config.Error` listing every
  `Problem` (source, key, message); `errors.Is` finds `ErrUnknownKey`,
  `ErrInvalidValue`, `ErrInlineSecret`, `ErrSecretUnavailable`,
  `ErrSyntax`, `ErrTooLarge` or `fs.ErrNotExist`. A `Validate() error`
  method on the config type runs last. An unusable config type returns
  `ErrSchema` instead.
- **Docs**: `ExampleYAML` writes a commented example file with the
  defaults, `EnvDocs` a Markdown table of the variables, `Fields` the
  key list.
- **Tests**: `Options.ReadFile` (an `fstest.MapFS`'s `ReadFile` fits),
  `LookupEnv` and `Environ` replace the file system and the environment.
- **Concurrency**: `Load` keeps no state and is safe for concurrent use.
  Configuration is read once; there is no reloading.

Guides: [loading configuration](docs/loading.md),
[secrets](docs/secrets.md) and
[documentation and flags](docs/documenting.md).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
