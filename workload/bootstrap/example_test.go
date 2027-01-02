package bootstrap_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// The document of the exec role, which the platform mounts read-only as
// config.json in the configuration directory.
func ExampleConfig_Marshal() {
	b, err := bootstrap.Config{
		Env:      map[string]string{"HTTP_PROXY": "http://proxy.internal:3128"},
		TrustDir: "/run/trust",
	}.Marshal()
	if err != nil {
		panic(err)
	}
	fmt.Println(string(b))
	// Output: {"protocol":1,"env":{"HTTP_PROXY":"http://proxy.internal:3128"},"trust_dir":"/run/trust"}
}

// A document of a protocol that is not known is refused.
func ExampleParseConfig() {
	_, err := bootstrap.ParseConfig([]byte(`{"protocol":2}`))
	fmt.Println(errors.Is(err, bootstrap.ErrProtocol))
	// Output: true
}

// The document of the relay role. The gateway's CA certificates and the token
// lie beside it, as gateway.pem and token.
func ExampleRelayConfig_Marshal() {
	b, err := bootstrap.RelayConfig{
		Listen:  netip.MustParseAddr("10.90.0.2"),
		Ports:   []uint16{80, 443},
		DNS:     true,
		Gateway: "gateway.example.com:7443",
	}.Marshal()
	if err != nil {
		panic(err)
	}
	fmt.Println(string(b))
	// Output: {"protocol":1,"listen":"10.90.0.2","ports":[80,443],"dns":true,"gateway":"gateway.example.com:7443"}
}

// The relay document is read with the same rules.
func ExampleParseRelayConfig() {
	c, err := bootstrap.ParseRelayConfig([]byte(`{"protocol":1,"listen":"10.90.0.2","gateway":"gateway.example.com:7443"}`))
	fmt.Println(c.Listen, c.Gateway, err)
	// Output: 10.90.0.2 gateway.example.com:7443 <nil>
}

// The relay document of a workload without a network: the relay listens on the
// loopback and reaches the gateway through the socket of the pipe role.
func ExampleRelayConfig_Marshal_socket() {
	b, err := bootstrap.RelayConfig{
		Listen:        netip.MustParseAddr("127.0.0.1"),
		Ports:         []uint16{80, 443, 3128},
		DNS:           true,
		Gateway:       "gateway.example.com:7443",
		GatewaySocket: "/run/pipe/gateway.sock",
	}.Marshal()
	if err != nil {
		panic(err)
	}
	fmt.Println(string(b))
	// Output: {"protocol":1,"listen":"127.0.0.1","ports":[80,443,3128],"dns":true,"gateway":"gateway.example.com:7443","gateway_socket":"/run/pipe/gateway.sock"}
}

// The document of the pipe role, as pipe.json.
func ExamplePipeConfig_Marshal() {
	b, err := bootstrap.PipeConfig{
		Socket:  "/run/pipe/gateway.sock",
		Address: "gateway.example.com:7443",
	}.Marshal()
	if err != nil {
		panic(err)
	}
	fmt.Println(string(b))
	// Output: {"protocol":1,"socket":"/run/pipe/gateway.sock","address":"gateway.example.com:7443"}
}

// A document names one address: a second member does not replace the first.
func ExampleParsePipeConfig() {
	_, err := bootstrap.ParsePipeConfig([]byte(
		`{"protocol":1,"socket":"/run/pipe/s","address":"a.example.com:1","address":"b.example.com:2"}`))
	fmt.Println(errors.Is(err, bootstrap.ErrInvalidConfig))
	// Output: true
}

// The argument vector that goes before the command of a workload.
func ExampleWrap() {
	command := append(bootstrap.Wrap("/run/bootstrap/bin"), "make", "test")
	fmt.Println(strings.Join(command, " "))
	// Output: /run/bootstrap/bin exec -- make test
}

// FromFS reads what bootstrapbuild wrote, also an embedded directory, and
// refuses a file that is not what the manifest says.
func ExampleFromFS() {
	_, err := bootstrap.FromFS(fstest.MapFS{
		"manifest.json": {Data: []byte(`{"version":"v0.1.0","protocol":1,"binaries":[` +
			`{"os":"linux","arch":"amd64","file":"bootstrap-linux-amd64","size":7,"sha256":"00"}]}`)},
		"bootstrap-linux-amd64": {Data: []byte("damaged")},
	})
	fmt.Println(errors.Is(err, bootstrap.ErrChecksum))
	// Output: true
}

// Anything but a bootstrap binary is refused.
func ExampleFromBytes() {
	_, err := bootstrap.FromBytes(bootstrap.Target{OS: "linux", Arch: "amd64"}, []byte("#!/bin/sh\n"))
	fmt.Println(errors.Is(err, bootstrap.ErrInvalidBinary))
	// Output: true
}

// Verify says what a file is.
func ExampleVerify() {
	file := strings.NewReader("#!/bin/sh\n")
	_, err := bootstrap.Verify(file, file.Size())
	fmt.Println(errors.Is(err, bootstrap.ErrInvalidBinary))
	// Output: true
}

// downloads stands for a provider of the application's own: it holds what it
// would fetch.
type downloads map[string][]byte

// Resolve implements bootstrap.BinaryProvider. The content goes through
// FromBytes, which checks that it is a bootstrap binary for the target.
func (d downloads) Resolve(ctx context.Context, t bootstrap.Target) (bootstrap.Artifact, error) {
	content, ok := d[t.Arch]
	if !ok {
		return bootstrap.Artifact{}, bootstrap.ErrNoBinary
	}
	provider, err := bootstrap.FromBytes(t, content)
	if err != nil {
		return bootstrap.Artifact{}, fmt.Errorf("download for %s: %w", t, err)
	}
	return provider.Resolve(ctx, t)
}

// First asks one provider after the other. Only ErrNoBinary goes on to the
// next one: a file that is not a bootstrap binary stops it.
func ExampleFirst() {
	provider := bootstrap.First(downloads{}, downloads{"amd64": []byte("#!/bin/sh\n")})
	for _, arch := range []string{"amd64", "arm64"} {
		_, err := provider.Resolve(context.Background(), bootstrap.Target{OS: "linux", Arch: arch})
		switch {
		case errors.Is(err, bootstrap.ErrNoBinary):
			fmt.Println(arch, "has no binary")
		case errors.Is(err, bootstrap.ErrInvalidBinary):
			fmt.Println(arch, "has an invalid binary")
		}
	}
	// Output:
	// amd64 has an invalid binary
	// arm64 has no binary
}

// The file that a platform puts into the container. It asks for the platform
// of the workload's image.
func ExampleInjection() {
	injection := bootstrap.Injection(downloads{}, "/run/bootstrap/bin")
	launch := isolation.Launch{
		Inject: []isolation.Injection{injection},
		Wrap:   bootstrap.Wrap(injection.Path),
	}
	_, err := launch.Inject[0].Open(context.Background(), isolation.Target{OS: "linux", Arch: "amd64"})
	fmt.Println(launch.Wrap, errors.Is(err, bootstrap.ErrNoBinary))
	// Output: [/run/bootstrap/bin exec --] true
}
