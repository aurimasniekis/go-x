package main

import (
	"cmp"
	"context"
	_ "embed" // the script of the container
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"time"

	workloads "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/docker"
)

// offlineScript is what the container without a network runs.
//
//go:embed offline.sh
var offlineScript string

const offlineName = "offline"

var errExit = errors.New("the container failed")

// runOffline runs one ordinary container without any network, writes its
// output to out as it comes, removes it and returns. No gateway, page or
// identity takes part: there is nothing the container could reach.
func runOffline(ctx context.Context, cfg Config, out io.Writer) (err error) {
	// A node that serves nothing: only its state directory and what closes with
	// it are used.
	n := &Node{cfg: cfg, log: cmp.Or(cfg.Logger, slog.New(slog.DiscardHandler)), stop: func() {}}
	n.cfg.times = cfg.times.withDefaults()
	defer n.Close() //nolint:contextcheck // it has its own bounded timeout, and ctx may have ended
	if n.dir, err = os.MkdirTemp("", "egressgateway-"); err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	n.onClose(func() { _ = os.RemoveAll(n.dir) })

	// A lock and a name prefix of its own, so that it runs beside a -docker
	// that serves from the same -out directory.
	if err := os.MkdirAll(cfg.Out, 0o700); err != nil {
		return fmt.Errorf("output directory: %w", err)
	}
	dir, err := filepath.Abs(cfg.Out)
	if err != nil {
		return fmt.Errorf("output directory: %w", err)
	}
	unlock, err := lockFile(filepath.Join(dir, ".offline.lock"))
	if err != nil {
		return err
	}
	n.onClose(unlock)

	open := cfg.containerHost
	if open == nil {
		open = n.dockerHost
	}
	// A name that no -out directory can have, as it holds a zero byte.
	host, err := open(ctx, namePrefix(dir+"\x00offline"), cfg.DockerGateway)
	if err != nil {
		return err
	}
	// docker.New wants a gateway, although a workload without a network never
	// uses it: nothing listens at this documentation address.
	_, rootsPEM, err := relayAuthority(ctx)
	if err != nil {
		return err
	}
	platform, err := host.platform(docker.Gateway{
		Address: netip.MustParseAddrPort("192.0.2.1:9"), ServerName: relayName, RootsPEM: rootsPEM,
	})
	if err != nil {
		return err
	}
	// The Runner wants an Access and does not call it without a network. Nor is
	// there a waiver: a Docker Engine can show every guarantee here.
	runner, err := workloads.New(platform, host.binaries, &access{},
		workloads.WithLogger(n.log.With(slog.String("component", "workload"))),
	)
	if err != nil {
		return fmt.Errorf("runner: %w", err)
	}
	if _, err := runner.Sweep(ctx, func(string, int64) bool { return false }); err != nil {
		return fmt.Errorf("remove leftovers: %w", err)
	}
	if host.cleanup != nil {
		defer func() { //nolint:contextcheck // it has its own bounded time, as ctx may have ended
			cleaning, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := host.cleanup(cleaning); err != nil {
				n.log.Warn("the helper image is left on the engine", "error", err.Error())
			}
		}()
	}

	spec := workloads.Spec{
		ID: offlineName, Tenant: containerTenant, Image: cmp.Or(cfg.image, containerImage),
		Command: []string{"bash", "-c", offlineScript},
		WorkDir: "/tmp", User: "65534",
		Isolation: workloads.Isolation{Network: workloads.NoNetwork},
	}
	n.log.Info("checking the isolation and starting the container; the first run pulls the image", "image", spec.Image)
	report, err := runner.Validate(ctx, spec)
	n.logReport(report)
	if err != nil {
		return notStarted(err)
	}
	w, err := runner.Start(ctx, spec)
	if err != nil {
		return notStarted(err)
	}
	// Deferred last, so it runs before the helper image is removed.
	defer func() { //nolint:contextcheck // it has its own bounded time, as ctx may have ended
		closing, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if e := w.Close(closing); e != nil {
			err = errors.Join(err, fmt.Errorf("the container or something of it may be left, the next run removes it: %w", e))
		}
	}()
	// Returns when the container has ended and all of its output is written.
	if err := w.FollowLogs(ctx, out, out); err != nil {
		return fmt.Errorf("follow the output: %w", err)
	}
	code, err := w.Wait(ctx)
	if err != nil {
		return fmt.Errorf("wait for the container: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("%w: exit code %s", errExit, strconv.Itoa(code))
	}
	return nil
}
