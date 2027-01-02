package roles

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/pki/trust"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
)

// relay runs network/relay as the configuration says, until a signal or a
// failure.
func (p Process) relay(ctx context.Context, args []string) int {
	values, err := onlyFlags(args, "--config")
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	config, err := relayClient(ctx, configDir(values))
	if err != nil {
		return p.fail(bootstrap.ExitError, err)
	}
	config.Logger = slog.New(slog.NewTextHandler(p.Stderr, nil))
	err = p.Relay(ctx, config)
	switch {
	case ctx.Err() != nil:
		return 0
	case errors.Is(err, relay.ErrInterfaceLost):
		return p.fail(bootstrap.ExitInterfaceLost, err)
	case err != nil:
		return p.fail(bootstrap.ExitError, err)
	}
	return 0
}

// relayClient reads the configuration of the relay in dir.
func relayClient(ctx context.Context, dir string) (relay.ClientConfig, error) {
	var none relay.ClientConfig
	content, err := readFile(filepath.Join(dir, bootstrap.RelayConfigFile), bootstrap.MaxConfigBytes)
	if err != nil {
		return none, err
	}
	c, err := bootstrap.ParseRelayConfig(content)
	if err != nil {
		return none, err
	}
	pem, err := readFile(below(dir, c.RootsFile, bootstrap.RootsFile), trust.MaxBundleBytes)
	if err != nil {
		return none, err
	}
	bundle, err := trust.ParsePEM(pem)
	if err != nil {
		return none, fmt.Errorf("roots of the gateway: %w", err)
	}
	roots := x509.NewCertPool()
	for _, certificate := range bundle.Certificates() {
		roots.AddCert(certificate)
	}
	tokenFile := below(dir, c.TokenFile, bootstrap.TokenFile)
	token := func(context.Context) (string, error) { return readToken(tokenFile) }
	// A relay without a token would accept connections only to drop them.
	if _, err := token(ctx); err != nil {
		return none, err
	}
	config := relay.ClientConfig{
		Listen:  c.Listen,
		Ports:   c.Ports,
		DNS:     c.DNS,
		Sources: c.Sources,
		Gateway: c.Gateway,
		TLS:     &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, ServerName: c.ServerName},
		Token:   token,
	}
	if socket := c.GatewaySocket; socket != "" {
		// Only the way to the gateway changes: TLS still verifies it by name.
		config.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}
	}
	return config, nil
}

// readToken returns the token in a file, without its line ending. Its errors
// never hold the content.
func readToken(name string) (string, error) {
	content, err := readFile(name, relay.MaxTokenLength+2)
	if err != nil {
		return "", err
	}
	content = bytes.TrimRight(content, "\r\n")
	if len(content) == 0 || len(content) > relay.MaxTokenLength {
		return "", errNoToken
	}
	return string(content), nil
}
