package docker_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/docker"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// standIn answers as an engine that is too old and holds no objects, so that
// the examples run without one.
func standIn() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = io.WriteString(w, `{"ID":"example","ServerVersion":"27.5.1","OSType":"linux",
				"Architecture":"x86_64","SecurityOptions":["name=seccomp,profile=builtin"]}`)
		case strings.HasSuffix(r.URL.Path, "/networks/bridge"):
			_, _ = io.WriteString(w, `{"Driver":"macvlan"}`)
		case strings.HasSuffix(r.URL.Path, "/volumes"):
			_, _ = io.WriteString(w, `{}`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
}

// noBinaries stands in for the helper binary; the stand-in engine refuses
// before one is needed.
type noBinaries struct{}

func (noBinaries) Resolve(context.Context, bootstrap.Target) (bootstrap.Artifact, error) {
	return bootstrap.Artifact{}, bootstrap.ErrNoBinary
}

// newPlatform is what an application does once. Its gateway certificate and
// helper binary come from its own configuration and build; here both are made
// up.
func newPlatform(engineURL string, opts ...docker.Option) (*docker.Platform, error) {
	return docker.New(
		// A Unix socket needs a client with a dialer of its own.
		docker.Engine{URL: engineURL},
		// Where the engine's containers reach the gateway, and what proves
		// that it is the gateway.
		docker.Gateway{
			Address: netip.MustParseAddrPort("192.0.2.10:8443"), ServerName: "gateway.example.com",
			RootsPEM: exampleRoots(),
		},
		// With the binary built by cmd/bootstrapbuild and embedded, this is
		// bootstrap.FromBytes or bootstrap.FromFS.
		noBinaries{},
		append([]docker.Option{docker.WithNamePrefix("myapp")}, opts...)...,
	)
}

func exampleRoots() []byte {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "example"},
		NotBefore: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// Capabilities says what the engine is. It is no evidence of isolation.
func ExampleNew() {
	engine := standIn()
	defer engine.Close()
	p, err := newPlatform(engine.URL)
	if err != nil {
		fmt.Println(err)
		return
	}
	c, err := p.Capabilities(context.Background())
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(c.Platform)
	fmt.Println(c.Support)
	// Output:
	// docker 27.5.1 rootful
	// incompatible
}

// Validate tries the engine before there is any workload, for example when the
// application starts.
func ExamplePlatform_Validate() {
	engine := standIn()
	defer engine.Close()
	p, err := newPlatform(engine.URL)
	if err != nil {
		fmt.Println(err)
		return
	}
	_, err = p.Validate(context.Background(), isolation.Profile{})
	if refused, ok := errors.AsType[*isolation.RefusedError](err); ok {
		for _, problem := range refused.Problems {
			fmt.Println(problem.Reason)
		}
	}
	// Output: the uplink network is not an ordinary bridge network
}

// A workload is prepared, started, waited for and closed. The stand-in refuses
// it, as an engine does that cannot isolate.
func ExamplePlatform_Prepare() {
	engine := standIn()
	defer engine.Close()
	p, err := newPlatform(engine.URL)
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	certificate := []byte("the certificate that the workload has to trust")
	in, err := p.Prepare(ctx, isolation.Launch{
		ID: "build-42", Generation: 1,
		Image: "alpine:3", Command: []string{"wget", "-qO-", "http://example.com"},
		DNS: true,
		// network.no_host cannot be shown, so it has to be waived.
		Profile: isolation.Profile{Waive: map[isolation.Guarantee]string{
			isolation.NoHost: "the hosts of our engines set rp_filter",
		}},
		Inject: []isolation.Injection{{
			Path: "/run/trust/ca.pem", Mode: 0o444,
			Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
				return isolation.Blob{
					Body: io.NopCloser(bytes.NewReader(certificate)),
					Size: int64(len(certificate)), SHA256: sha256.Sum256(certificate),
				}, nil
			},
		}},
		// For the relay only: the workload never sees the token.
		GatewayToken: func(context.Context) (string, time.Time, error) {
			return "token of this workload", time.Now().Add(time.Hour), nil
		},
	})
	if err != nil {
		_, refused := errors.AsType[*isolation.RefusedError](err)
		fmt.Println("refused:", refused)
		return
	}
	// Close removes everything, also when ctx has ended.
	defer func() { _ = in.Close(ctx) }()
	if err := in.Start(ctx); err != nil {
		fmt.Println(err)
		return
	}
	go func() {
		// Isolation that is lost, or can no longer be confirmed, stops the
		// workload; Wait then returns an error matching isolation.ErrBroken.
		<-in.Broken()
	}()
	code, err := in.Wait(ctx)
	fmt.Println(code, err)
	// Output: refused: true
}

// With WithSocketRelay a workload with a gateway has no network interface
// besides the loopback: its relay reaches the gateway through a pipe. The
// profile needs no waiver, and no Subnet is given. The stand-in refuses the
// workload, as an engine does that cannot isolate.
func ExampleWithSocketRelay() {
	engine := standIn()
	defer engine.Close()
	p, err := newPlatform(engine.URL, docker.WithSocketRelay())
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	in, err := p.Prepare(ctx, isolation.Launch{
		ID: "build-44", Generation: 1,
		// Programs need no proxy settings here either.
		Image: "alpine:3", Command: []string{"wget", "-qO-", "http://example.com"},
		DNS: true,
		GatewayToken: func(context.Context) (string, time.Time, error) {
			return "token of this workload", time.Now().Add(time.Hour), nil
		},
	})
	if err != nil {
		_, refused := errors.AsType[*isolation.RefusedError](err)
		fmt.Println("refused:", refused)
		return
	}
	defer func() { _ = in.Close(ctx) }()
	if err := in.Start(ctx); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(in.Wait(ctx))
	// Output: refused: true
}

// A workload without a network needs no gateway and no waiver. Its output can
// be followed while it runs. The stand-in has no helper binary, so nothing is
// prepared here.
func ExamplePlatform_PrepareNoNetwork() {
	engine := standIn()
	defer engine.Close()
	p, err := newPlatform(engine.URL)
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	in, err := p.PrepareNoNetwork(ctx, isolation.Launch{
		ID: "build-43", Generation: 1, Image: "alpine:3", Command: []string{"make"},
	})
	if err != nil {
		fmt.Println("no helper binary:", errors.Is(err, bootstrap.ErrNoBinary))
		return
	}
	defer func() { _ = in.Close(ctx) }()
	if err := in.Start(ctx); err != nil {
		fmt.Println(err)
		return
	}
	if f, ok := in.(isolation.LogFollower); ok {
		// Returns when the workload has ended and all of it is written.
		if err := f.FollowLogs(ctx, os.Stdout, os.Stderr); err != nil {
			fmt.Println(err)
		}
	}
	fmt.Println(in.Wait(ctx))
	// Output: no helper binary: true
}

// ValidateNoNetwork tries the engine for workloads without a network.
func ExamplePlatform_ValidateNoNetwork() {
	engine := standIn()
	defer engine.Close()
	p, err := newPlatform(engine.URL)
	if err != nil {
		fmt.Println(err)
		return
	}
	report, err := p.ValidateNoNetwork(context.Background(), isolation.Profile{})
	if err != nil {
		// Here the stand-in has no helper binary; an engine that cannot
		// isolate gives an *isolation.RefusedError.
		fmt.Println("not validated:", errors.Is(err, bootstrap.ErrNoBinary))
		return
	}
	fmt.Println(report.NoNetwork)
	// Output: not validated: true
}

// Sweep removes what processes left that did not close their instances.
func ExamplePlatform_Sweep() {
	engine := standIn()
	defer engine.Close()
	p, err := newPlatform(engine.URL)
	if err != nil {
		fmt.Println(err)
		return
	}
	stillRunning := map[string]int64{"build-42": 1}
	removed, err := p.Sweep(context.Background(), func(id string, generation int64) bool {
		return stillRunning[id] == generation
	})
	fmt.Println(removed, err)
	// Output: 0 <nil>
}
