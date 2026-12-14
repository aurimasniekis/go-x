# hello

A placeholder example that shows how example projects are laid out: one
runnable program that combines the `ulid` and `logger` modules to log a line
carrying a fresh ULID as its request ID. Real examples follow the same shape.

## Run

```sh
cd examples/hello
go run .
go test ./...
```

## What to copy

- `go.mod` requires released go-x versions, as your own project would. The
  repository's workspace (`make work`) swaps in the code at HEAD for local
  development; CI builds the example both ways.
- `main.go` keeps the work in a `run` function that takes its dependencies
  as arguments, so `main_test.go` can test it without a process.
