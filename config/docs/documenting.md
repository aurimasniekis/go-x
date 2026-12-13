---
title: Documentation and flags
weight: 30
summary: Generate an example YAML file and a table of environment variables from the configuration struct, and expose every key as a command-line flag.
---

The struct that `Load` fills also describes itself: keys, types, defaults,
variables and `desc` tags.

## An example YAML file

`ExampleYAML` returns a commented file with every key and its default (or
zero) value. Secrets are commented out with a reference placeholder:

```go
out, err := config.ExampleYAML[Config]()
if err != nil {
    return err
}
os.Stdout.Write(out)
```

```yaml
# HTTP server.
http:
  # Address to listen on.
  addr: :8080
  # Request timeout.
  timeout: 30s

# Database.
db:
  # Database password.
  # password: file:/path/to/password
```

Loading the output gives the defaults back, so a test can keep a checked-in
`config.example.yaml` in sync:

```go
func TestExampleConfig(t *testing.T) {
    want, err := config.ExampleYAML[Config]()
    if err != nil {
        t.Fatal(err)
    }
    got, err := os.ReadFile("config.example.yaml")
    if err != nil || !bytes.Equal(got, want) {
        t.Errorf("config.example.yaml is stale; regenerate it")
    }
}
```

A common pattern is a `config example` subcommand that prints it.

## Environment documentation

`EnvDocs` returns a Markdown table of the variables under a prefix,
including the `_FILE` form of secrets:

```go
table, err := config.EnvDocs[Config]("APP")
```

```text
| Variable | Key | Type | Default | Description |
| -------- | --- | ---- | ------- | ----------- |
| APP_HTTP_ADDR | http.addr | string | :8080 | Address to listen on. |
| APP_DB_PASSWORD, APP_DB_PASSWORD_FILE | db.password | secret |  | Database password. |
```

(Variable names and keys are formatted as code in the real output.)

For any other format, `Fields` lists the keys with their variable, type,
default, description and whether they are secret.

## Flags

`RegisterFlags` defines one flag per key that has a text form and is not a
secret, named by its dotted key. The usage text shows the description, the
default and the variable:

```go
flags, err := config.RegisterFlags[Config](flag.CommandLine, "APP")
if err != nil {
    return err
}
flag.Parse()
loaded, err := config.Load[Config](config.Options{Prefix: "APP", Flags: flags})
```

```text
  -http.addr value
        Address to listen on. (default :8080) [$APP_HTTP_ADDR]
```

Values are checked as they are set, so the flag package reports a
malformed value itself; Load checks them again and reports them with their
source (`flag --http.addr`). Boolean keys are boolean flags (`-debug`).
RegisterFlags fails, defining nothing, when the flag set already has a flag
of the same name.

`Options.Flags` is a plain `map[string]string` of dotted keys to raw
values, so other flag libraries can fill it too.
