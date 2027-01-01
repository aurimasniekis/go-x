//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

// A forwarded port is a tunnel or nothing.
func TestForwardRules(t *testing.T) {
	t.Parallel()
	echo := greeter(t)
	listed, err := gateway.HostList(echo.target())
	if err != nil {
		t.Fatal(err)
	}
	allow := func(v gateway.Verdict) gateway.DeciderFunc {
		v.Allow = true
		return func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return v, nil }
	}
	tunnel := gateway.Verdict{Passthrough: true}
	excepted := gateway.WithTunnelExceptions(listed)
	for name, tt := range map[string]struct {
		opts   []gateway.Option
		decide gateway.DeciderFunc
		target string
		code   string
	}{
		"required without an exception": {decide: allow(tunnel), code: "tunnel_refused"},
		"no passthrough":                {opts: []gateway.Option{excepted}, decide: allow(gateway.Verdict{}), code: "tunnel_refused"},
		"denied":                        {opts: []gateway.Option{excepted}, decide: func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return gateway.Verdict{}, nil }, code: "denied"},
		"with a credential":             {opts: []gateway.Option{excepted}, decide: allow(gateway.Verdict{Passthrough: true, Credential: "c"}), code: "tunnel_unsupported"},
		"to an address":                 {opts: []gateway.Option{excepted}, decide: allow(tunnel), target: "127.0.0.1:1", code: "ip_literal"},
		"panic in the exceptions": {opts: []gateway.Option{gateway.WithTunnelExceptions(func(gateway.Operation) bool {
			panic("boom")
		})}, decide: allow(tunnel)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := transparentEnv(t, tt.opts...)
			e.decider.Set(tt.decide)
			target := tt.target
			if target == "" {
				target = echo.target()
			}
			s := serve(t, e.gateway, 5432, gateway.Transparent{Forwards: map[uint16]string{5432: target}})
			if got, _ := io.ReadAll(s.dial(t)); len(got) != 0 {
				t.Errorf("read %q", got)
			}
			if tt.code != "" {
				if got := e.next(); got.Code != tt.code {
					t.Errorf("code %q, want %q", got.Code, tt.code)
				}
			}
		})
	}
}

type panickingCertificates struct{}

func (panickingCertificates) Certificate(context.Context, string, string) (*tls.Certificate, error) {
	panic("boom")
}

// A panic on a connection of a transparent listener closes that connection.
func TestTransparentPanicClosesTheConnection(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t, gateway.WithCertificates(panickingCertificates{}))
	s := serve(t, e.gateway, 443, gateway.Transparent{})
	for range 2 {
		if _, err := s.tlsTo(t, e.caConfig(gatewaytest.Host)); err == nil {
			t.Fatal("served")
		}
	}
	eventually(t, "end of the flows", func() bool { return e.gateway.Stats().Flows == 0 })
}

// An upgrade with the client's own credentials goes over its own upstream
// connection and still works.
func TestWebSocketKeepsClientCredentials(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		return gateway.Verdict{Allow: true, KeepClientCredentials: true}, nil
	})
	e.up.respond = switching("websocket")
	s := e.dialSocket("proxy inspected", "Authorization: Bearer own\r\n")
	if s.resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d", s.resp.StatusCode)
	}
	s.line(t, "hello")
	if r, _ := e.up.last(t); r.Header.Get("Authorization") != "Bearer own" {
		t.Errorf("Authorization %q", r.Header.Get("Authorization"))
	}
}
