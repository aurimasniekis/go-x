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
	err = pipe.Run(ctx, pipe.Config{
		Socket:          c.Socket,
		Address:         c.Address,
		MaxConnections:  c.MaxConnections,
		IdleTimeout:     time.Duration(c.IdleTimeoutMillis) * time.Millisecond,
		DialTimeout:     time.Duration(c.DialTimeoutMillis) * time.Millisecond,
		ShutdownTimeout: time.Duration(c.ShutdownTimeoutMillis) * time.Millisecond,
		Logger:          slog.New(slog.NewTextHandler(p.Stderr, nil)),
		// Only now do connections succeed, and the signals stop it in order.
		Ready: func() { _, _ = fmt.Fprintln(p.Stderr, "bootstrap: piping") },
	})
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	return 0
}
