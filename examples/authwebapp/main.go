// Command authwebapp is a small reference web application that shows how the
// go-x authentication modules fit together: password sign-in, TOTP two-factor
// authentication with recovery codes, "Sign in with SSO" through any OpenID
// Connect provider, sessions, API tokens and role-based access.
//
// Run it with `go run .` inside examples/authwebapp and open
// http://localhost:8080. See README.md for the architecture, the flows and
// what a production application must add.
package main

import (
	"context"
	"crypto/rand"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/config"
	"github.com/aurimasniekis/go-x/httpserver"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

func main() { os.Exit(realMain(os.Args[1:])) }

// realMain returns the exit code, so that deferred cleanup runs before the
// process exits.
func realMain(args []string) int {
	flags := flag.NewFlagSet("authwebapp", flag.ContinueOnError)
	configPath := flags.String("config", "", "optional YAML configuration file")
	if err := flags.Parse(args); err != nil {
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	settings, err := loadSettings(*configPath, os.LookupEnv)
	if err == nil {
		err = run(ctx, settings, log)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "authwebapp:", err)
		return 1
	}
	return 0
}

// run opens the database, applies the migrations and serves the app until ctx
// ends. Everything it needs comes in as arguments, so tests can drive the
// pieces without a process.
func run(ctx context.Context, settings Settings, log *slog.Logger) error {
	if !settings.SecretKey.IsSet() {
		// Handy for a first try; a real deployment sets a stable key.
		log.Warn("no secret_key configured: using a random one, sessions end when the app restarts")
		settings.SecretKey = config.NewSecret(rand.Text() + rand.Text())
	}
	db, err := sqlitedb.Open(ctx, settings.Database, sqlitedb.WithLock())
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = db.Close() }()

	app, err := newApp(ctx, Deps{
		DB:        db,
		Settings:  settings,
		Logger:    log,
		AuditSink: audit.NewSlogSink(log),
	})
	if err != nil {
		return err
	}

	g := &httpserver.Group{ShutdownTimeout: 10 * time.Second, Logger: log}
	g.Add("web", httpserver.New(app.Handler(), httpserver.Config{Addr: settings.Addr}))
	log.Info("listening", "addr", settings.Addr, "public_url", settings.PublicURL, "sso", settings.ssoEnabled())
	return g.Run(ctx)
}
