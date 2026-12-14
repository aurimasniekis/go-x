// Command authspa is a minimal single-page app flow on top of auth/webapi: a
// small Go server mounts the JSON sign-in API and serves a static page
// written in plain JavaScript (no build step) that signs in with and without
// a TOTP second factor, enrolls and uses recovery codes, calls the service's
// own routes with the CSRF header and signs out.
//
// Run it with `go run .` inside examples/authspa and open
// http://localhost:8080. See README.md.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() { os.Exit(realMain(os.Args[1:])) }

// realMain returns the exit code, so that deferred cleanup runs first.
func realMain(args []string) int {
	flags := flag.NewFlagSet("authspa", flag.ContinueOnError)
	addr := flags.String("addr", "127.0.0.1:8080", "address to listen on")
	public := flags.String("public-url", "http://localhost:8080", "origin the page is opened from")
	db := flags.String("db", "", "SQLite file for users, sessions, tokens and throttling; empty keeps everything in memory")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	// AUTHSPA_SECRET (32 bytes or more) must stay the same across restarts
	// of a database; without it a random one is made and old sessions and
	// recovery codes stop working.
	secret := []byte(os.Getenv("AUTHSPA_SECRET"))
	if len(secret) == 0 {
		secret = []byte(rand.Text() + rand.Text())
		log.Warn("AUTHSPA_SECRET is not set: using a random secret for this run")
	}
	if err := run(ctx, Config{PublicURL: *public, Database: *db, Secret: secret, Logger: log}, *addr, log); err != nil {
		fmt.Fprintln(os.Stderr, "authspa:", err)
		return 1
	}
	return 0
}

// run serves the app until ctx ends. Everything it needs comes in as
// arguments, so tests can drive it without a process.
func run(ctx context.Context, cfg Config, addr string, log *slog.Logger) error {
	app, err := newApp(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = app.Close() }()

	srv := &http.Server{Addr: addr, Handler: app.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "addr", addr, "public_url", cfg.PublicURL, "demo_user", demoUser, "demo_password", demoPassword)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}
