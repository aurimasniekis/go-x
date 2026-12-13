---
title: Loading configuration
weight: 10
summary: Describe the configuration as a struct, load it from defaults, a YAML file, the environment and flags, read the sources, and handle every problem at once.
---

`config.Load` builds one typed value from four layers. Each layer overrides
the one before it:

1. **Defaults**: the `default` tag of each field, in environment syntax,
   or the zero value.
2. **The YAML file** named by `Options.Path`.
3. **The environment**: variables under `Options.Prefix`, from the process
   environment or, where it lacks a name, the `Options.Dotenv` file.
4. **Flags**: `Options.Flags`, usually built by `RegisterFlags`.

## Describe the configuration

```go
type Config struct {
    Name string `yaml:"name" default:"api" desc:"Service name."`
    HTTP struct {
        Addr    string        `yaml:"addr" default:":8080" desc:"Address to listen on."`
        Timeout time.Duration `yaml:"timeout" default:"30s" desc:"Request timeout."`
    } `yaml:"http" desc:"HTTP server."`
    Tags   []string          `yaml:"tags" desc:"Labels added to every metric."`
    Routes []Route           `yaml:"routes" desc:"Proxy routes (YAML only)."`
    Bind   netip.Addr        `yaml:"bind" env:"BIND_ADDR" desc:"Source address."`
    Debug  bool              `yaml:"debug" env:"-" desc:"Not settable from the environment."`
}
```

- **Keys** are named the way yaml.v3 names them: the `yaml` tag, or the
  lower-cased field name. `yaml:"-"` skips a field, `yaml:",inline"`
  merges an embedded struct's keys into its parent.
- **Groups** are plain structs: their fields become keys of their own
  (`http.addr`). Structs with an `UnmarshalText` or `UnmarshalYAML`
  method, `Secret` and `time.Time` are single values, not groups.
- **Defaults** use the environment syntax below and are checked when the
  type is first used: a default that does not parse is an `ErrSchema`
  error.
- **desc** feeds `ExampleYAML`, `EnvDocs` and the flag usage text.

## Environment variables

With `Prefix: "APP"`, each key gets a variable: the prefix, then the dotted
key upper-cased with dots and dashes turned into underscores.
`http.timeout` becomes `APP_HTTP_TIMEOUT`. An `env:"NAME"` tag replaces the
part after the prefix (`APP_BIND_ADDR` above); `env:"-"` removes the
variable. Without a prefix there is no environment layer.

Values use the same syntax as default tags:

| Type | Syntax |
| ---- | ------ |
| string, `[]byte` | as given, not trimmed |
| bool | `true`, `false`, `1`, `0` (`strconv.ParseBool`) |
| integers, floats | base 10; out-of-range values are errors |
| `time.Duration`, `Duration` | `30s`, `1h30m`, `7d`, `1d12h`; a bare number other than `0` is an error |
| `ByteSize` | `512`, `64KB`, `1.5MiB` (KB = 1000, KiB = 1024) |
| `encoding.TextUnmarshaler` | whatever `UnmarshalText` accepts |
| lists | comma-separated: `a, b, c` |
| maps | comma-separated `key=value` pairs |

An empty variable counts as unset, so `APP_NAME=` keeps the lower layer's
value. A variable in the process environment hides the `.env` file's, even
when it is empty. Load never changes the process environment.

Lists of structs, `any` fields and other types without a text form have no
variable and no flag; set them in the YAML file.

## The YAML file

The file is decoded strictly. These are errors, each reported with the file
and line:

- a key the struct does not have (`ErrUnknownKey`), including `yaml:"-"`
  fields and keys inside list items;
- a key written twice in one mapping (`ErrSyntax`);
- a value of the wrong shape or type: a list for a string, `30` for a
  duration, `yes` for a boolean (`ErrInvalidValue`);
- a second document after `---` (`ErrSyntax`);
- a file larger than `Options.MaxFileSize`, 1 MiB by default
  (`ErrTooLarge`).

An empty file, a file with only comments and a `null` value all leave the
lower layer's value alone. Anchors, aliases and merge keys (`<<`) work; a
document that expands to far more values than its size allows, nests deeper
than 100 levels, or contains an alias that includes itself is refused
(`ErrSyntax`). Merging is shallow, as in YAML: a key written next to a merge
replaces the merged value whole, it does not merge into it. Numbers in the
file are plain base-10 values (`0x10`, `0o7` and `1_000` are not integers
here); sizes and durations are strings or plain numbers as described above.
Lists and maps in the file replace the default, they are not merged.

A missing file is an error wrapping `fs.ErrNotExist`, unless
`Options.FileOptional` is set. A common pattern takes the path from a
`-config` flag or a variable, with an optional default:

```go
path := cmp.Or(*configFlag, os.Getenv("APP_CONFIG"))
loaded, err := config.Load[Config](config.Options{
    Path:         cmp.Or(path, "config.yaml"),
    FileOptional: path == "",
    Prefix:       "APP",
})
```

## Sources

`Loaded.Sources` maps every key to the layer that set it:

```go
for _, f := range fields { // from config.Fields[Config]("APP")
    logger.Info("config", "key", f.Key, "source", loaded.Sources[f.Key].String())
}
```

The text forms are `default`, `file config.yaml:12`, `env APP_HTTP_ADDR`,
`dotenv APP_HTTP_ADDR (line 3)` and `flag --http.addr`. A secret read
through its `_FILE` variable names that variable.

`Loaded.UnknownEnv` lists variables with the prefix that no key uses,
usually typos. Load only reports them, unless you
turn on strict mode (below); log a warning or fail, as suits the service. The
list needs the whole environment: Load reads `os.Environ`, or
`Options.Environ` when `LookupEnv` is replaced.

## Code defaults

`Options.Defaults` takes a `func() T` that builds defaults in code, for
values a tag cannot express:

```go
loaded, err := config.Load[Config](config.Options{
    Defaults: func() Config { return DefaultConfig() },
    Path:     "config.yaml",
    Prefix:   "APP",
})
```

The function's result is the starting value. A `default` tag then fills only
the fields the result left at their zero value, so code beats tags, and the
file, the environment and flags beat both. Fields the function set report
the source `default`. A value of any other type makes Load return an error
wrapping `ErrSchema`.

## Strict environment

By default unknown prefixed variables are only listed in `UnknownEnv`. Set
`Options.StrictEnv` to make each one an error that wraps `ErrUnknownKey`
and names the variable (never its value) and where it was found, the
environment or the .env file:

```go
config.Options{
    Prefix:             "APP",
    StrictEnv:          true,
    AllowEnv:           []string{"APP_CONFIG"}, // exact names the program uses itself
    ExcludeEnvPrefixes: []string{"APP_AGENT_"}, // another program's variables
}
```

`AllowEnv` and `ExcludeEnvPrefixes` (full prefixes, an empty one is
ignored) apply to `UnknownEnv` too. A variable that a key uses is always
read, whatever the exclusions. Strict mode needs the whole environment, as
`UnknownEnv` does, and without `Prefix` it does nothing.

## List values

A slice field's variable, flag or default tag is a comma-separated list:
items are trimmed of surrounding white space, empty items are dropped
(`"a,,b, ,"` is `[a b]`), and an empty or all-separator value is an empty
list. There is no escape for a comma inside an item; set such values in the
YAML file. Maps are `k=v,k2=v2` with the same trimming.

## Errors

Load collects every problem from every layer and returns them together in
a `*config.Error`:

```text
config: 3 problems:
  - file config.yaml:2: http.adr: unknown key
  - env APP_HTTP_TIMEOUT: http.timeout: invalid duration "30": use a number with a unit, like 30s, 5m, 2h or 7d
  - flag --bogus: no such flag
```

Each `Problem` has a `Source`, a `Key` and a message, and unwraps to a
sentinel, so `errors.Is(err, config.ErrUnknownKey)` works on the error Load
returns. Messages never contain a secret's value. `Error.UnknownEnv` holds
the unknown variables too, since a typo often explains a missing value.

A type Load cannot use (not a struct, two keys on one variable, a default
that does not parse) is a programmer error: Load returns an error wrapping
`ErrSchema`, not a `*config.Error`.

## Validation

When `*Config` has a `Validate() error` method, Load calls it after
everything else succeeded. Return a `config.Problem` with a `Key` to have
Load add the value's source, and join several with `errors.Join`:

```go
func (c *Config) Validate() error {
    var errs []error
    if c.HTTP.Timeout <= 0 {
        errs = append(errs, config.Problem{Key: "http.timeout", Msg: "must be positive"})
    }
    if len(c.Routes) == 0 {
        errs = append(errs, errors.New("at least one route is required"))
    }
    return errors.Join(errs...)
}
```

reports, when the timeout came from the environment,
`env APP_HTTP_TIMEOUT: http.timeout: must be positive`.

## Testing

Replace the file system and the environment:

```go
files := fstest.MapFS{"config.yaml": {Data: []byte("http:\n  addr: :9000\n")}}
vars := map[string]string{"APP_HTTP_TIMEOUT": "5s"}
loaded, err := config.Load[Config](config.Options{
    Path:      "config.yaml",
    Prefix:    "APP",
    ReadFile:  files.ReadFile,
    LookupEnv: func(k string) (string, bool) { v, ok := vars[k]; return v, ok },
})
```

## Reloading

Load reads the configuration once. There is no file watching or hot
reload: restart the process, or call Load again yourself and swap the
result in where your program can handle it.
