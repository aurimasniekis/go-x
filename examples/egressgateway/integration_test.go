//go:build integration

// The tests of this file run -docker against a real Docker Engine, the one of
// DOCKER_HOST. They pull one image, pinned by digest, and use no other network
// than this machine's. DOCKER_TOOLS_IMAGE replaces the image, and
// GOX_DOCKER_GATEWAY_IP the address at which containers reach this machine.
//
// go test -tags integration -run '^TestIntegration' .

package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/auditchain"
)

func integrationConfig(out string) Config {
	return Config{
		PageAddr: "127.0.0.1:0", ProxyAddr: "127.0.0.1:0", Out: out, Docker: true,
		DockerGateway: os.Getenv("GOX_DOCKER_GATEWAY_IP"), image: os.Getenv("DOCKER_TOOLS_IMAGE"),
	}
}

// eventually asks until done is true. A real engine has no event to wait for.
func eventually(ctx context.Context, t *testing.T, what string, done func() bool) {
	t.Helper()
	for !done() {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out: %s", what)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// onEngine lists the containers, networks, volumes and images whose names
// begin with the prefix.
func onEngine(t *testing.T, prefix string) []string {
	t.Helper()
	e, err := newEngine(os.Getenv("DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	defer e.client.CloseIdleConnections()
	var containers []struct{ Names []string }
	var networks []struct{ Name string }
	var volumes struct{ Volumes []struct{ Name string } }
	var images []struct{ RepoTags []string }
	for path, out := range map[string]any{
		"/containers/json?all=1": &containers, "/networks": &networks, "/volumes": &volumes, "/images/json": &images,
	} {
		if err := e.call(t.Context(), http.MethodGet, path, out); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	for _, c := range containers {
		names = append(names, c.Names...)
	}
	for _, n := range networks {
		names = append(names, n.Name)
	}
	for _, v := range volumes.Volumes {
		names = append(names, v.Name)
	}
	for _, i := range images {
		names = append(names, i.RepoTags...)
	}
	var mine []string
	for _, name := range names {
		if strings.HasPrefix(strings.TrimPrefix(name, "/"), prefix+"-") {
			mine = append(mine, name)
		}
	}
	return mine
}

func TestIntegrationContainer(t *testing.T) { //nolint:paralleltest // one engine
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	logged := &logs{}
	cfg := integrationConfig(filepath.Join(t.TempDir(), "out"))
	cfg.Logger = slog.New(slog.NewTextHandler(logged, nil))
	prefix := namePrefix(cfg.Out)
	n, err := Start(ctx, cfg)
	if err != nil {
		t.Fatalf("start: %v\n%s", err, logged)
	}
	defer n.Close()
	c := n.container.Load()
	shown := func(want string) {
		t.Helper()
		eventually(ctx, t, "the output shows "+want+":\n"+c.logs(ctx), func() bool { return strings.Contains(c.logs(ctx), want) })
	}

	// 4. The write waits; one approval, however often it is asked for.
	shown("== 4.")
	shown("approval_required")
	var pending []approval.Request
	eventually(ctx, t, "a request waits for approval", func() bool {
		pending, err = n.approvals.List(ctx, approval.Filter{AllTenants: true, State: approval.Pending})
		return err != nil || len(pending) > 0
	})
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending approvals: %d, %v", len(pending), err)
	}
	if status, body := onPage(t, n, "/approve", url.Values{
		"id": {pending[0].ID}, "version": {"1"},
	}); status != http.StatusOK {
		t.Fatalf("approve: %d %s", status, body)
	}
	shown("item created (credential accepted)")

	// 5. Revoking cuts the open stream and everything after it.
	shown("stream open: event 1")
	if status, body := onPage(t, n, "/container/revoke", url.Values{}); status != http.StatusOK {
		t.Fatalf("revoke: %d %s", status, body)
	}
	shown("== done")
	output := c.logs(ctx)
	t.Log(output)

	for _, want := range []string{
		// 1
		"three items (credential accepted)", "issuer:", "a file from the fake repository",
		// 2
		"forbidden.example.com is not on the allow list",
		// 3
		"direct to an address: curl exit", "own DNS server: unreachable", "own DNS over HTTPS: curl exit",
		// 5
		"after that: curl exit",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("the output lacks %q", want)
		}
	}
	// Refused with the reason over plain HTTP and over TLS.
	if got := strings.Count(output, "not on the allow list"); got != 2 {
		t.Errorf("the reason is shown %d times", got)
	}
	for _, not := range []string{"stream ended: curl exit 0", "a datagram was sent", n.secret.Reveal()} {
		if strings.Contains(output, not) {
			t.Errorf("the output holds %q", not)
		}
	}
	identity := c.identity
	for _, host := range []string{"forbidden.example.com", "git.example.com"} {
		action := "gateway.deny"
		if host == "git.example.com" {
			action = "gateway.allow"
		}
		audited(t, n, action+" of "+host+" by "+identity, func(r auditchain.Record) bool {
			return r.Event.Action == action && r.Event.Actor.ID == identity && strings.Contains(r.Event.Target.ID, host)
		})
	}
	page := getPage(t, n)
	for _, want := range []string{identity, "Waived: <strong>network.no_host</strong>", "forbidden.example.com"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(page+logged.String(), n.secret.Reveal()) {
		t.Error("the page or the log holds the upstream secret")
	}

	// Closing removes everything of the container.
	if status, body := onPage(t, n, "/container/close", url.Values{}); status != http.StatusOK {
		t.Fatalf("close: %d %s", status, body)
	}
	for _, left := range onEngine(t, prefix) {
		if !strings.Contains(left, "-helper:") {
			t.Errorf("left after closing: %s", left)
		}
	}
	n.Close()
	if left := onEngine(t, prefix); len(left) != 0 {
		t.Errorf("left on the engine: %v\n%s", left, logged)
	}
	t.Run("without a network", func(t *testing.T) { offlineOnEngine(t, cfg.Out) })
}

// marks collects output and notes when each of the marks first showed.
type marks struct {
	logs
	want []string
	at   map[string]time.Time
}

// Write implements io.Writer. One goroutine writes the output of a workload.
func (m *marks) Write(p []byte) (int, error) {
	n, err := m.logs.Write(p)
	for _, w := range m.want {
		if _, seen := m.at[w]; !seen && strings.Contains(m.String(), w) {
			m.at[w] = time.Now()
		}
	}
	return n, err
}

// offlineOnEngine runs -docker -no-network.
func offlineOnEngine(t *testing.T, out string) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	logged := &logs{}
	cfg := integrationConfig(out)
	cfg.NoNetwork, cfg.Logger = true, slog.New(slog.NewTextHandler(logged, nil))
	output := &marks{want: []string{"working: 1", "== done"}, at: map[string]time.Time{}}
	if err := runOffline(ctx, cfg, output); err != nil {
		t.Fatalf("run: %v\n%s\n%s", err, output, logged)
	}
	t.Log(output.String())
	for _, want := range []string{
		"IPv4 routes: 0", "working: 3", "an address: curl exit", "a name: curl exit", "== done",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("the output lacks %q", want)
		}
	}
	// The script sleeps for three seconds between the two: output that only
	// came at the end would show them together.
	if between := output.at["== done"].Sub(output.at["working: 1"]); between < time.Second {
		t.Errorf("the output was not followed: %v between the first line and the last", between)
	}
	dir, err := filepath.Abs(out)
	if err != nil {
		t.Fatal(err)
	}
	if left := onEngine(t, namePrefix(dir+"\x00offline")); len(left) != 0 {
		t.Errorf("left on the engine: %v\n%s", left, logged)
	}
}

// A program that is killed leaves its container, and the next start with the
// same -out directory removes it.
func TestIntegrationLeftovers(t *testing.T) { //nolint:paralleltest // one engine
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	dir := t.TempDir()
	program := filepath.Join(dir, "egressgateway")
	if output, err := exec.CommandContext(ctx, "go", "build", "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, output)
	}
	cfg := integrationConfig(filepath.Join(dir, "out"))
	prefix := namePrefix(cfg.Out)
	args := []string{"-docker", "-page", "127.0.0.1:0", "-proxy", "127.0.0.1:0", "-out", cfg.Out}
	if cfg.DockerGateway != "" {
		args = append(args, "-docker-gateway", cfg.DockerGateway)
	}
	killed := exec.CommandContext(ctx, program, args...)
	// Where the program finds its build tool. Its state stays in the test's
	// directory, as a killed program cannot remove it.
	killed.Env = append(os.Environ(), "TMPDIR="+dir)
	out := &logs{}
	killed.Stdout, killed.Stderr = io.Discard, out
	if err := killed.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = killed.Process.Kill() }()
	eventually(ctx, t, "the program serves with its container: "+out.String(), func() bool {
		return strings.Contains(out.String(), "msg=serving")
	})
	before := onEngine(t, prefix)
	if err := killed.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = killed.Wait()
	if len(before) < 4 {
		t.Fatalf("the program made only %v", before)
	}

	logged := &logs{}
	cfg.Logger = slog.New(slog.NewTextHandler(logged, nil))
	n, err := Start(ctx, cfg)
	if err != nil {
		t.Fatalf("start again: %v\n%s", err, logged)
	}
	defer n.Close()
	if !strings.Contains(logged.String(), "removed what an earlier process left") {
		t.Errorf("nothing was swept:\n%s", logged)
	}
	n.Close()
	if left := onEngine(t, prefix); len(left) != 0 {
		t.Errorf("left on the engine: %v\n%s", left, logged)
	}
}
