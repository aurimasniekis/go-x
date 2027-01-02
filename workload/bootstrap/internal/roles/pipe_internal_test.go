package roles

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
)

// Every limit of pipe.json reaches the pipe.
func TestPipeConfigLimits(t *testing.T) {
	t.Parallel()
	c, err := bootstrap.ParsePipeConfig([]byte(`{"protocol":1,"socket":"/run/s","address":"127.0.0.1:1",
		"max_connections":2,"idle_timeout_ms":3,"dial_timeout_ms":4,"shutdown_timeout_ms":5}`))
	if err != nil {
		t.Fatal(err)
	}
	got := pipeConfig(c)
	if got.Socket != "/run/s" || got.Address != "127.0.0.1:1" || got.MaxConnections != 2 ||
		got.IdleTimeout != 3*time.Millisecond || got.DialTimeout != 4*time.Millisecond ||
		got.ShutdownTimeout != 5*time.Millisecond {
		t.Errorf("pipeConfig = %+v", got)
	}
}
