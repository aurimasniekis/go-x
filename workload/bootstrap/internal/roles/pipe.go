package roles

import (
	"context"
	"fmt"
	"log/slog"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/pipe"
)

// pipe copies the connections to a Unix socket to the one address of the
// configuration, until a signal. It reads no token and no certificate, and the
// bytes it carries are the TLS of others.
func (p Process) pipe(ctx context.Context, args []string) int {
	values, err := onlyFlags(args, "--config")
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	content, err := readFile(filepath.Join(configDir(values), bootstrap.PipeConfigFile), bootstrap.MaxConfigBytes)
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	c, err := bootstrap.ParsePipeConfig(content)
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	config := pipeConfig(c)
	config.Logger = slog.New(slog.NewTextHandler(p.Stderr, nil))
	// Only now do connections succeed, and the signals stop it in order.
	config.Ready = func() { _, _ = fmt.Fprintln(p.Stderr, "bootstrap: piping") }
	if err := pipe.Run(ctx, config); err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	return 0
}

// pipeConfig is the document as the pipe takes it: a limit that it does not
// name stays zero, which is the default of the pipe.
func pipeConfig(c bootstrap.PipeConfig) pipe.Config {
	millis := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	return pipe.Config{
		Socket:          c.Socket,
		Address:         c.Address,
		MaxConnections:  c.MaxConnections,
		IdleTimeout:     millis(c.IdleTimeoutMillis),
		DialTimeout:     millis(c.DialTimeoutMillis),
		ShutdownTimeout: millis(c.ShutdownTimeoutMillis),
	}
}
