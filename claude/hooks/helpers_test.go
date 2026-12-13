package hooks_test

import (
	"context"
	"net"
	"testing"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

// pipeEnv returns an Env whose connections are served by s over net.Pipe.
func pipeEnv(t *testing.T, s *hooks.Server, token string) hooks.Env {
	t.Helper()
	return hooks.Env{
		Network: "pipe", Address: "x", Token: token,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			cl, sv := net.Pipe()
			go s.ServeConn(context.WithoutCancel(ctx), sv) // the dial ctx ends once connected
			return cl, nil
		},
	}
}

// session registers name on s and returns its Env.
func session(t *testing.T, s *hooks.Server, name string) hooks.Env {
	t.Helper()
	reg, err := s.Register(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Unregister(name) })
	return pipeEnv(t, s, reg.Token)
}
