// Command hello is the smallest example project: it combines two go-x
// modules, ulid and logger, to log one line that carries a fresh ULID.
//
// Run it with `go run .` inside examples/hello.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/aurimasniekis/go-x/logger"
	"github.com/aurimasniekis/go-x/ulid"
)

func main() {
	if err := run(context.Background(), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "hello:", err)
		os.Exit(1)
	}
}

// run writes one JSON log line to w. Both the request ID in the context and
// the logger configuration come from go-x modules.
func run(ctx context.Context, w io.Writer) error {
	log, _, err := logger.New(w, logger.Config{Level: "info", Format: "json"}, logger.WithService("hello", "dev"))
	if err != nil {
		return fmt.Errorf("create logger: %w", err)
	}
	ctx = logger.WithAttrs(ctx, slog.String("request_id", ulid.New().String()))
	log.InfoContext(ctx, "hello from go-x")
	return nil
}
