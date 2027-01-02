package main

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/redact"
)

// publication is the publish form.
func publication(name, content, expect string) url.Values {
	return url.Values{"name": {name}, "content": {content}, "expect": {expect}}
}

// reportedUntil waits for reports until ok says so.
func reportedUntil(t *testing.T, n *Node, what string, ok func() bool) {
	t.Helper()
	ctx := timeout(t)
	for {
		written := n.written.wait()
		if ok() {
			return
		}
		select {
		case <-written:
		case <-ctx.Done():
			t.Fatalf("not reported: %s", what)
		}
	}
}

// A revision is not done while an open flow still waits to be decided with it.
func TestPendingFlowsAreNotDone(t *testing.T) {
	t.Parallel()
	var hold sync.Mutex
	n, _ := start(t, func(c *Config) {
		c.wrapDecider = func(next gateway.Decider) gateway.Decider {
			return gateway.DeciderFunc(func(ctx context.Context, op gateway.Operation, first bool) (gateway.Verdict, error) {
				if !first {
					hold.Lock()
					defer hold.Unlock()
				}
				return next.Decide(ctx, op, first)
			})
		}
	})
	w := n.work(t, "build-agent")
	_, body := openStream(t, proxyClient(t, n, w, trusting(t, n, w.tenant)), w)
	defer func() { _ = body.Close() }()

	hold.Lock()
	release := sync.OnceFunc(hold.Unlock)
	defer release()
	publish(t, n, docAccess, strings.Replace(string(firstAccess), "id: pinned", "id: pinned\n    disabled: true", 1))
	_, head, err := n.store.Active(t.Context(), docAccess)
	if err != nil {
		t.Fatal(err)
	}
	pending := 0
	reportedUntil(t, n, "the new revision", func() bool {
		c, err := n.store.Converged(t.Context(), docAccess, head.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		if c.Done() {
			t.Fatalf("done while a flow is not decided again: %+v", c)
		}
		for _, f := range c.Behind {
			if f.Sequence == head.Sequence {
				pending = f.Pending
			}
		}
		return pending > 0
	})
	release()
	reportedUntil(t, n, "done", func() bool {
		c, err := n.store.Converged(t.Context(), docAccess, head.Sequence)
		return err == nil && c.Done()
	})
}

// A gateway that was expected and never reported keeps a revision from being
// done.
func TestPageShowsMissingGateways(t *testing.T) {
	t.Parallel()
	for name, token := range map[string]string{"alone": "", "follower expected": testToken} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n, _ := start(t, withToken(token))
			reportedUntil(t, n, "itself", func() bool {
				_, head, err := n.store.Active(t.Context(), docEmergency)
				if err != nil {
					t.Fatal(err)
				}
				c, err := n.store.Converged(t.Context(), docEmergency, head.Sequence)
				return err == nil && c.Done()
			})
			_, head, err := n.store.Active(t.Context(), docAccess)
			if err != nil {
				t.Fatal(err)
			}
			reportedUntil(t, n, "itself", func() bool {
				c, err := n.store.Converged(t.Context(), docAccess, head.Sequence)
				return err == nil && c.Done()
			})
			page := getPage(t, n)
			yes, missing := strings.Count(page, "<td>yes</td>"), strings.Contains(page, "<td>"+followerName+" </td>")
			if token == "" && (yes != 2 || missing) {
				t.Errorf("alone: %d yes, missing %v", yes, missing)
			}
			if token != "" && (yes != 0 || !missing) {
				t.Errorf("without the follower: %d yes, missing %v", yes, missing)
			}
		})
	}
}

// A source that is gone is logged once, not at every retry.
func TestFailingReportsAreLoggedOnce(t *testing.T) {
	t.Parallel()
	leader, _ := start(t, withToken(testToken))
	var reports reportCounter
	follower, logged := start(t, func(c *Config) {
		c.Follow = leader.pageURL
		c.FollowerToken = redact.NewSecret(testToken)
		c.wrapTransport = reports.wrap
	})
	leader.Close()
	// A third report of a document starts after its second failure was logged,
	// if it is logged at all.
	before := reports.counts()
	ctx := timeout(t)
	for {
		sent := reports.sent.wait()
		now := reports.counts()
		if now[docAccess] >= before[docAccess]+3 && now[docEmergency] >= before[docEmergency]+3 {
			break
		}
		select {
		case <-sent:
		case <-ctx.Done():
			t.Fatalf("no reports: %v", now)
		}
	}
	follower.Close()
	if got := strings.Count(logged.String(), "report failed"); got != 2 {
		t.Errorf("%d warnings for two documents", got)
	}
}

// reportCounter counts the reports a follower sends, by document.
type reportCounter struct {
	sent notifier // a report is about to be sent
	mu   sync.Mutex
	n    map[string]int
}

func (r *reportCounter) wrap(next http.RoundTripper) http.RoundTripper {
	return roundTrip(func(req *http.Request) (*http.Response, error) {
		// A report is the one POST a follower makes; see revisions.Client.
		if req.Method == http.MethodPost {
			r.mu.Lock()
			if r.n == nil {
				r.n = map[string]int{}
			}
			r.n[req.URL.Query().Get("name")]++
			r.mu.Unlock()
			r.sent.fire()
		}
		return next.RoundTrip(req)
	})
}

func (r *reportCounter) counts() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.n)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Close delivers what the shutdown itself records.
func TestCloseDeliversTheLastEvents(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var stored []string
	n, _ := start(t, func(c *Config) {
		c.stored = func(e audit.Event) {
			mu.Lock()
			defer mu.Unlock()
			stored = append(stored, e.Action)
		}
	})
	w := n.work(t, "build-agent")
	_, body := openStream(t, proxyClient(t, n, w, trusting(t, n, w.tenant)), w)
	defer func() { _ = body.Close() }()
	n.Close()
	mu.Lock()
	defer mu.Unlock()
	// The stream was open until Close cut it.
	if !slices.Contains(stored, "gateway.cancel") && !slices.Contains(stored, "gateway.end") || n.undelivered != 0 {
		t.Errorf("left %d, stored %q", n.undelivered, stored)
	}
}

// With the store away, Close does not wait for ever, and says what is lost.
func TestCloseSaysWhatItCouldNotDeliver(t *testing.T) {
	t.Parallel()
	n, logged := start(t, func(c *Config) { c.times.drain = 200 * time.Millisecond })
	n.audit.store.off.Store(true)
	w := n.work(t, "build-agent")
	call(t, proxyClient(t, n, w, trusting(t, n, w.tenant)), http.MethodGet, serviceURL(w, hostAPI, "/items"), "")
	n.Close()
	n.Close() // again does nothing
	if n.undelivered == 0 || !strings.Contains(logged.String(), "audit events not delivered") {
		t.Errorf("left %d\n%s", n.undelivered, logged)
	}
}

// With a store that does not answer, Close gives up at its limit: the buffer
// would give each delivery 10 seconds.
func TestCloseStopsAtItsLimit(t *testing.T) {
	t.Parallel()
	var hang atomic.Bool
	n, logged := start(t, func(c *Config) {
		c.times.drain = 200 * time.Millisecond
		c.wrapAudit = func(next audit.Sink) audit.Sink {
			return audit.SinkFunc(func(ctx context.Context, e audit.Event) error {
				if !hang.Load() {
					return next.Write(ctx, e)
				}
				<-ctx.Done()
				return ctx.Err()
			})
		}
	})
	hang.Store(true)
	w := n.work(t, "build-agent")
	call(t, proxyClient(t, n, w, trusting(t, n, w.tenant)), http.MethodGet, serviceURL(w, hostAPI, "/items"), "")
	started := time.Now()
	n.Close()
	if took := time.Since(started); took > 8*time.Second {
		t.Errorf("Close took %v", took)
	}
	if n.undelivered == 0 || !strings.Contains(logged.String(), "audit events not delivered") {
		t.Errorf("left %d\n%s", n.undelivered, logged)
	}
}

// The files are for their owner only, the workload's file does not say where
// the page is, and no file with a token stays.
func TestWorkloadFiles(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	dir, err := os.Stat(n.cfg.Out)
	if err != nil || dir.Mode().Perm() != 0o700 {
		t.Errorf("directory: %v %v", dir.Mode(), err)
	}
	files, err := filepath.Glob(filepath.Join(n.cfg.Out, "*"))
	if err != nil || len(files) != 6 {
		t.Fatalf("files: %q %v", files, err)
	}
	for _, name := range files {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", filepath.Base(name), info.Mode(), err)
		}
	}
	env, err := os.ReadFile(filepath.Join(n.cfg.Out, w.name+".env"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(env), "export HTTPS_PROXY=") || strings.Contains(string(env), n.pageURL) {
		t.Errorf("the workload's file:\n%s", env)
	}
	n.Close()
	left, err := filepath.Glob(filepath.Join(n.cfg.Out, "*.env"))
	if err != nil || len(left) != 0 {
		t.Errorf("left: %q %v", left, err)
	}
}

func TestOutputDirectoryOfOthersIsRefused(t *testing.T) {
	t.Parallel()
	needIPv6(t)
	for name, mode := range map[string]os.FileMode{"anyone": 0o777, "group only": 0o770} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "out")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, mode); err != nil {
				t.Fatal(err)
			}
			n, err := Start(timeout(t), Config{PageAddr: "127.0.0.1:0", ProxyAddr: "127.0.0.1:0", Out: dir})
			if err == nil {
				n.Close()
				t.Fatal("accepted")
			}
		})
	}
}

// What appears at a path after it was cleared is not written through.
func TestCreateFileRefusesWhatIsThere(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	victim, link := filepath.Join(dir, "victim"), filepath.Join(dir, "planted.env")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := createFile(link, []byte("token")); err == nil {
		t.Error("written through a link")
	}
	got, err := os.ReadFile(victim)
	if err != nil || string(got) != "keep" {
		t.Errorf("the target: %q %v", got, err)
	}
}
