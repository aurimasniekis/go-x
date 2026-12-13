---
title: Secrets
weight: 20
summary: "Keep passwords and tokens out of configuration files and logs with the Secret type, NAME_FILE variables and file: or env: references."
---

Declare passwords, tokens and keys as `config.Secret`:

```go
type Config struct {
    DB struct {
        URL      string        `yaml:"url"`
        Password config.Secret `yaml:"password" desc:"Database password."`
    } `yaml:"db"`
}
```

## Where a secret can come from

With `Prefix: "APP"`, `db.password` can be set from:

| Source | Example | Notes |
| ------ | ------- | ----- |
| the variable | `APP_DB_PASSWORD=s3cret` | the value itself |
| its `_FILE` variable | `APP_DB_PASSWORD_FILE=/run/secrets/db` | the file's content, trailing newlines removed |
| a file reference | `password: file:/run/secrets/db` | in the YAML file or the variable |
| a variable reference | `password: env:DB_PASSWORD` | in the YAML file or the variable |

Setting both `APP_DB_PASSWORD` and `APP_DB_PASSWORD_FILE` is an error. The
`.env` file counts as environment, so it may hold either.

In the YAML file a secret must be a reference. A literal is refused with
`ErrInlineSecret`, and the message names the variables to use instead:

```text
file config.yaml:5: db.password: a secret must not be written in the file; use file:<path> or env:<NAME>, or set APP_DB_PASSWORD or APP_DB_PASSWORD_FILE
```

Flags cannot set secrets: command lines show up in process lists and shell
history.

References are resolved after all layers are applied, and only for the
layer that won: when the environment overrides a `file:` reference in the
YAML file, that file is never read. A file that is missing, unreadable,
empty or larger than `Options.MaxFileSize`, or a referenced variable that
is unset or empty, is reported with `ErrSecretUnavailable` (and
`ErrTooLarge` or `fs.ErrNotExist` where they apply). Relative paths are
relative to the working directory. A value read through a reference is
used as is; it is not itself read as a reference.

Errors about a reference never repeat the path or variable name it holds,
because a mistyped secret (`APP_PW=file:hunter2`) would end up in logs;
the problem names the configuration key and the layer instead. Only
regular files are read: a FIFO, device or directory is refused with
`ErrSecretUnavailable` rather than blocking. (The configuration and `.env`
files are not held to this, so `/dev/stdin` or a process substitution works
as `Options.Path`.) With a custom `Options.ReadFile` the function must bound
its own reads, since the size limit is checked after it returns; if it
returns an error that is not an `*fs.PathError`, the secret error leaves its
text out, as it could contain the path.

A `file:` reference reads any file the process can read. The
configuration file, the `.env` file and the environment are trusted
input: do not build them from untrusted data, or a user who controls a
reference can read arbitrary files into a configuration value.

A literal environment value that happens to start with `file:` or `env:`
is read as a reference. Put such a value in a file and use `_FILE`.

Secrets inside lists and maps (`[]config.Secret`, a struct in a list) must
be references too; they are resolved while the file is read.

## The Secret type

A `Secret` prints as `[REDACTED]` (or nothing when empty) everywhere: every
`fmt` verb including `%#v` and `%x`, `log/slog`, `encoding/json`, YAML and
`MarshalText`, including when the Secret sits in an unexported struct field
(`%+v`, `%#v`, `%p` and the slog text handler). The value is held behind
a pointer and the type is not comparable, so `==` on a Secret, or on a
struct holding one, does not compile. Only `Value` returns the value:

```go
db, err := sql.Open("pgx", dsn(cfg.DB.URL, cfg.DB.Password.Value()))

logger.Info("config", "db", cfg.DB)          // {URL:... Password:[REDACTED]}
```

- `IsSet` reports whether the secret is non-empty; check it in `Validate`
  for required secrets.
- `Equal` compares against untrusted input in time that does not depend
  on the contents.
- `NewSecret` wraps a value from elsewhere, for example in tests.

Load's error messages never contain a secret's value, including values
that fail to parse.
