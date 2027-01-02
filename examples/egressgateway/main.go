// Command egressgateway runs the go-x gateway modules together in one
// process: policies with revisions, approvals, credentials the workload never
// sees, an explicit proxy and transparent access, a certificate authority per
// tenant, workload identities and an audit log. A second process started with
// -follow serves the same policies.
//
// Run it with `go run .` inside examples/egressgateway and open
// http://127.0.0.1:8080. With -docker it also starts an ordinary container
// that has no way out but this gateway, and with -docker -no-network it only
// runs a container without any network. See README.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/aurimasniekis/go-x/redact"
)

// tokenVariable holds the token a follower presents. It is read from the
// environment so that it does not show in the process list.
const tokenVariable = "EGRESSGATEWAY_FOLLOWER_TOKEN"

func main() { os.Exit(realMain(os.Args[1:])) }

// realMain returns the exit code, so that deferred cleanup runs first.
func realMain(args []string) int {
	flags := flag.NewFlagSet("egressgateway", flag.ContinueOnError)
	var cfg Config
	flags.StringVar(&cfg.PageAddr, "page", "127.0.0.1:8080", "loopback address of the web page")
	flags.StringVar(&cfg.ProxyAddr, "proxy", "127.0.0.1:3128", "loopback address of the explicit proxy")
	flags.StringVar(&cfg.Out, "out", "egressgateway-run", "directory for the workloads' files")
	flags.StringVar(&cfg.Follow, "follow", "", "page URL of the gateway whose policies to serve")
	flags.BoolVar(&cfg.Docker, "docker", false, "start an ordinary container behind the gateway, on the engine of DOCKER_HOST")
	flags.BoolVar(&cfg.NoNetwork, "no-network", false, "with -docker: only run a container without any network, print its output and exit")
	flags.StringVar(&cfg.DockerGateway, "docker-gateway", "", "IPv4 address of this machine that containers reach (default: found out from the engine)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// From the first signal on, signals do what they do by default again: a
	// second one ends the program without waiting for the drain.
	context.AfterFunc(ctx, stop)

	cfg.FollowerToken = redact.NewSecret(os.Getenv(tokenVariable))
	cfg.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(ctx, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "egressgateway:", err)
		return 1
	}
	return 0
}

// run serves until ctx ends.
func run(ctx context.Context, cfg Config) error {
	if cfg.Follow != "" && cfg.FollowerToken.Reveal() == "" {
		return fmt.Errorf("%w: -follow needs %s", errConfig, tokenVariable)
	}
	if cfg.Docker && cfg.Follow != "" {
		// A follower has no approvals to show.
		return fmt.Errorf("%w: -docker does not go with -follow", errConfig)
	}
	if !cfg.Docker && cfg.DockerGateway != "" {
		return fmt.Errorf("%w: -docker-gateway needs -docker", errConfig)
	}
	if cfg.NoNetwork {
		if !cfg.Docker {
			return fmt.Errorf("%w: -no-network needs -docker", errConfig)
		}
		return runOffline(ctx, cfg, os.Stdout)
	}
	n, err := Start(ctx, cfg)
	if err != nil {
		return err
	}
	defer n.Close() //nolint:contextcheck // it has its own bounded timeout, and ctx has ended by then
	cfg.Logger.Info("serving", "page", n.pageURL, "proxy", n.proxyAddr, "files", cfg.Out)
	<-ctx.Done()
	return nil
}
