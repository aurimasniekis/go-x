//go:build integration && linux && (amd64 || arm64)

// The suite again with WithSocketRelay, whose launches have the zero Profile,
// and what only that option has. The tests run in parallel, so that the whole
// suite stays within its time limit.
//
// The attacks do not run in parallel: like TestIntegrationNoNetwork, they may
// take one fixed subnet.
//
// What is not run again: the tests of a workload without a network, which the
// option does not change, and TestIntegrationNoIPv6, since there is no
// interface to look at.
package docker_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

func TestIntegrationSocketRelayPreflight(t *testing.T) {
	t.Parallel()
	preflight(t, newSocketEnv(t))
}

func TestIntegrationSocketRelayConformance(t *testing.T) {
	t.Parallel()
	conformance(t, newSocketEnv)
}

func TestIntegrationSocketRelayAttacks(t *testing.T) {
	attacks(t, newSocketEnv(t), "fd5e:7a11:50c7::/64")
}

func TestIntegrationSocketRelayForgedFrames(t *testing.T) {
	t.Parallel()
	forgedFrames(t, newSocketEnv(t))
}

// curl and git, with no proxy settings, go through the relay on the loopback.
func TestIntegrationSocketRelayProxyIgnoringClients(t *testing.T) {
	t.Parallel()
	proxyIgnoringClients(t, newSocketEnv(t))
}

func TestIntegrationSocketRelayManyStarts(t *testing.T) {
	t.Parallel()
	manyStarts(t, newSocketEnv(t))
}

func TestIntegrationSocketRelaySweep(t *testing.T) {
	t.Parallel()
	sweep(t, newSocketEnv(t))
}

func TestIntegrationSocketRelayImageLabels(t *testing.T) {
	t.Parallel()
	imageLabels(t, newSocketEnv(t))
}

func TestIntegrationSocketRelayVsock(t *testing.T) {
	t.Parallel()
	vsock(t, newSocketEnv(t))
}

// The ports of the relay on the loopback are taken for the workload.
func TestIntegrationSocketRelayPorts(t *testing.T) {
	t.Parallel()
	e := newSocketEnv(t)
	taken := []string{"tcp:127.0.0.1:80", "tcp:127.0.0.1:443", "tcp:0.0.0.0:80", "udp:127.0.0.1:53"}
	free := []string{"tcp:127.0.0.1:8081"}
	code, out := run(t, e.platform(t), e.attackLaunch(t, "ports", "ports", append(append([]string{}, taken...), free...)))
	t.Log(out)
	if code != 0 || !strings.Contains(out, "DONE") {
		t.Fatalf("exit code %d", code)
	}
	for _, target := range taken {
		if !strings.Contains(out, "TAKEN "+target) {
			t.Errorf("%s is not taken", target)
		}
	}
	for _, target := range free {
		if !strings.Contains(out, "FREE "+target) {
			t.Errorf("%s is not free", target)
		}
	}
}

// A pipe or a relay that is killed during a transfer cuts it, breaks the
// workload and leaves no way to the gateway.
func TestIntegrationSocketRelayLoss(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"pipe", "relay"} {
		t.Run(role, func(t *testing.T) { lose(t, newSocketEnv(t), role) })
	}
}

func lose(t *testing.T, e *env, role string) {
	t.Helper()
	// It goes on after the download, so that only the platform ends it.
	l := e.launch("loss", e.alpine, "sh", "-c", "wget -qO- http://upstream.test/stream; echo ENDED=$?; sleep 600")
	in, err := e.platform(t).Prepare(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	upstream := e.gateway.upstream
	waitFor(t, "the transfer", func() bool {
		var out strings.Builder
		if err := in.Logs(t.Context(), &out, &out); err != nil {
			t.Fatal(err)
		}
		return strings.Count(out.String(), "line") > 3
	})
	// Beside the workload, which the platform stops, in its namespace.
	holder := "container:" + e.find(t, "holder", "loss", 1)
	get := func(path string) string {
		return e.output(t, holder, "wget", "-qO-", "-T", "10", "http://upstream.test/"+path)
	}
	if out := get("before"); !strings.Contains(out, "reached /before") {
		t.Fatalf("control: %s", out)
	}
	if upstream.cut.Load() != 0 {
		t.Fatal("the transfer ended on its own")
	}
	status := e.proxy.call(t, http.MethodPost, "/containers/"+e.find(t, role, "loss", 1)+"/kill", nil, nil, nil)
	if status != http.StatusNoContent {
		t.Fatalf("kill the %s: status %d", role, status)
	}
	select {
	case <-in.Broken():
	case <-time.After(time.Minute):
		t.Fatal("not broken")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if _, err := in.Wait(ctx); !errors.Is(err, isolation.ErrBroken) {
		t.Errorf("Wait = %v", err)
	}
	waitFor(t, "the end of the transfer", func() bool { return upstream.cut.Load() == 1 })
	var out strings.Builder
	if err := in.Logs(t.Context(), &out, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "ENDED=0") {
		t.Error("the cut transfer looks complete")
	}
	if got := get("after"); upstream.count("/after") != 0 || strings.Contains(got, "reached") {
		t.Errorf("there is still a way to the gateway: %s", got)
	}
}

// stalledDownloads is how many answers TestIntegrationSocketRelayStalled asks
// for and leaves unread: more than the pipe carries at once.
const stalledDownloads = 600

// What TestIntegrationSocketRelayStalled allows, with a margin over what is
// calculated: of the pipe's memory for each connection that it carries, and of
// that in TCP sockets, 256 KiB of receive buffer and what the kernel reserves.
const (
	pipeConnections   = 512
	memoryPerDownload = 768 << 10
	socketPerDownload = 288 << 10
)

// Downloads that are not read, more than the pipe carries, do not end it: it
// closes further connections, and what it holds for each of the others stays
// within the bound. The memory is logged.
func TestIntegrationSocketRelayStalled(t *testing.T) {
	t.Parallel()
	e := newSocketEnv(t)
	l := e.attackLaunch(t, "stalled", "stall", []string{strconv.Itoa(stalledDownloads)})
	in, err := e.platform(t).Prepare(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	pipe := e.find(t, "pipe", "stalled", 1)
	// The kernel took the settings.
	settings := e.output(t, "container:"+pipe, "cat", "/proc/sys/net/ipv4/tcp_rmem", "/proc/sys/net/ipv4/tcp_wmem")
	if got := strings.Join(strings.Fields(settings), " "); got != "4096 131072 262144 4096 16384 262144" {
		t.Errorf("TCP buffers of the pipe: %s", got)
	}
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A few connections of the preflight may still hold a place.
	waitFor(t, "the downloads and a refused connection", func() bool {
		return e.gateway.upstream.count("/flood") >= pipeConnections-12 &&
			strings.Contains((&victim{e: e, name: pipe}).logs(t), "too many connections")
	})
	var usage, sockets, own, limit uint64
	// The buffers fill for a while after the last request.
	for range 5 {
		time.Sleep(time.Second)
		var stats struct {
			Memory struct {
				Usage uint64
				Limit uint64
				Stats map[string]uint64
			} `json:"memory_stats"`
		}
		e.proxy.call(t, http.MethodGet, "/containers/"+pipe+"/stats", url.Values{"stream": {"0"}, "one-shot": {"1"}}, nil, &stats)
		m := stats.Memory
		usage, sockets = max(usage, m.Usage), max(sockets, m.Stats["sock"])
		own, limit = max(own, m.Stats["anon"]), m.Limit
	}
	downloads := e.gateway.upstream.count("/flood")
	if downloads > pipeConnections {
		t.Errorf("%d downloads through a pipe of %d connections", downloads, pipeConnections)
	}
	each := usage / uint64(max(downloads, 1))
	t.Logf("pipe with %d stalled downloads: %d MiB of %d MiB, of which TCP sockets %d MiB and its own %d MiB: "+
		"%d KiB for each, of which TCP sockets %d KiB",
		downloads, usage>>20, limit>>20, sockets>>20, own>>20, each>>10, sockets/uint64(max(downloads, 1))>>10)
	if usage == 0 || sockets == 0 {
		t.Fatal("the engine reports no memory")
	}
	if each > memoryPerDownload {
		t.Errorf("%d KiB for each download, more than %d", each>>10, memoryPerDownload>>10)
	}
	if most := uint64(max(downloads, 1)) * socketPerDownload; sockets > most {
		t.Errorf("TCP sockets hold %d MiB, more than %d", sockets>>20, most>>20)
	}
	if !e.inspect(t, pipe).State.Running {
		t.Error("the pipe ended")
	}
	select {
	case <-in.Broken():
		t.Error("broken")
	default:
	}
}

// waitFor waits at most a minute until done says so.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); !done(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("waited in vain for " + what)
		}
	}
}
