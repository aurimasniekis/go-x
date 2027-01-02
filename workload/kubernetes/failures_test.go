package kubernetes_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

func enforce(c *fakecluster.Cluster, on bool) {
	c.Do(func(c *fakecluster.Cluster) { c.Unenforced = !on })
}

func TestLatePolicy(t *testing.T) {
	t.Parallel()
	t.Run("arrives", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		enforce(e.c, false)
		timer := time.AfterFunc(150*time.Millisecond, func() { enforce(e.c, true) })
		defer timer.Stop()
		started := time.Now()
		in := e.running(t, launch("a"))
		if time.Since(started) < 150*time.Millisecond {
			t.Error("passed before the policy was in force")
		}
		if err := in.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("never arrives", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, kubernetes.WithGateTimeout(5*time.Second))
		enforce(e.c, false)
		l := launch("a")
		_, err := e.platform.Prepare(t.Context(), l)
		refused(t, err, isolation.NoDirectTCP4)
		if e.c.Started(e.name(l)) || len(e.leftovers()) != 0 {
			t.Errorf("ran %v, left %v", e.c.Started(e.name(l)), e.leftovers())
		}
	})
	t.Run("the Pod is removed between prepare and start", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		l := launch("a")
		in := e.prepare(t, l)
		e.c.Remove("/api/v1/namespaces/work/pods/" + e.name(l))
		refused(t, in.Start(t.Context()), "")
	})
	t.Run("lost between prepare and start", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, kubernetes.WithGateTimeout(5*time.Second))
		l := launch("a")
		in := e.prepare(t, l)
		enforce(e.c, false)
		refused(t, in.Start(t.Context()), "")
		if e.c.Started(e.name(l)) {
			t.Error("the workload ran")
		}
	})
}

func TestEvicted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.running(t, launch("a"))
	e.c.Evict(e.pod(t))
	code, err := waitFor(t, in)
	if code != 137 || !errors.Is(err, kubernetes.ErrEvicted) || errors.Is(err, isolation.ErrBroken) {
		t.Errorf("Wait = %d, %v", code, err)
	}
	if err := in.Close(t.Context()); err != nil || len(e.leftovers()) != 0 {
		t.Errorf("Close = %v, left %v", err, e.leftovers())
	}
}

// A Pod that someone else removed may still run on its node.
func TestDeletedPod(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.running(t, launch("a"))
	e.c.Remove(e.pod(t))
	broken(t, in)
	if _, err := waitFor(t, in); !errors.Is(err, isolation.ErrBroken) || !errors.Is(err, isolation.ErrStopUnconfirmed) {
		t.Errorf("Wait = %v", err)
	}
}

func TestAPIUnreachable(t *testing.T) {
	t.Parallel()
	t.Run("for a moment", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, kubernetes.WithLostAfter(6*time.Second))
		in := e.running(t, launch("a"))
		offline(e.c, true)
		select {
		case <-in.Broken():
			t.Fatal("broken after a moment")
		case <-time.After(200 * time.Millisecond):
		}
		offline(e.c, false)
		select {
		case <-in.Broken():
			t.Fatal("broken after the server was back")
		case <-time.After(6500 * time.Millisecond):
		}
	})
	t.Run("an interval longer than lost after", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, kubernetes.WithCheckInterval(time.Hour), kubernetes.WithLostAfter(12*time.Second))
		in := e.running(t, launch("a"))
		select {
		case <-in.Broken():
			t.Fatal("a healthy workload broke")
		case <-time.After(14 * time.Second):
		}
		offline(e.c, true)
		broken(t, in)
	})
	t.Run("for too long", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, kubernetes.WithCallTimeout(2*time.Second))
		in := e.running(t, launch("a"))
		offline(e.c, true)
		broken(t, in)
		if _, err := waitFor(t, in); !errors.Is(err, isolation.ErrStopUnconfirmed) {
			t.Errorf("Wait = %v", err)
		}
		offline(e.c, false)
		if err := in.Close(t.Context()); err != nil || len(e.leftovers()) != 0 {
			t.Errorf("Close = %v, left %v", err, e.leftovers())
		}
	})
}

// The garbage collector removes what an anchor owns in any order. None may
// open the workload, and the gateway detaches.
func TestDeletedAnchor(t *testing.T) {
	t.Parallel()
	orders := [][]string{
		{"policy", "pod", "service"},
		{"policy", "service", "pod"},
		{"pod", "policy", "service"},
		{"pod", "service", "policy"},
		{"service", "policy", "pod"},
		{"service", "pod", "policy"},
	}
	for _, order := range orders {
		t.Run(strings.Join(order, " "), func(t *testing.T) {
			t.Parallel()
			// Without checks, so that only the cluster acts.
			e := newEnv(t, kubernetes.WithCheckInterval(time.Hour), kubernetes.WithLostAfter(time.Hour))
			l := launch("a")
			in := e.running(t, l)
			name := e.name(l)
			paths := map[string]string{
				"policy": policyPath + name, "pod": "/api/v1/namespaces/work/pods/" + name,
				"service": "/api/v1/namespaces/gw/services/" + name,
			}
			pod := e.pod(t)
			kube := probe.Target{Kind: probe.TCP, Address: "10.96.0.1:443"}
			for _, what := range order {
				e.c.Remove(paths[what])
				if e.c.Get(pod) != nil && e.c.Reach(pod, kube) == probe.Reached {
					t.Fatalf("the workload is open after %s was removed", what)
				}
			}
			if err := in.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, namespace := range []string{"work", "gw", "ctl"} {
		t.Run("the anchor in "+namespace, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			l := launch("a")
			in := e.running(t, l)
			e.c.Remove("/api/v1/namespaces/" + namespace + "/configmaps/" + e.name(l))
			broken(t, in)
			_, _ = waitFor(t, in)
			if !slices.Contains(e.gw.history(), "detach a/1") {
				t.Errorf("calls %v", e.gw.history())
			}
			if err := in.Close(t.Context()); err != nil || len(e.leftovers()) != 0 {
				t.Errorf("Close = %v, left %v", err, e.leftovers())
			}
		})
	}
}

func TestInjection(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	big := bytes.Repeat([]byte("0123456789abcdef"), 100<<10) // 1.6 MiB
	file := func(path string, content []byte) isolation.Injection {
		return isolation.Injection{Path: path, Mode: 0o444, Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
			return isolation.Blob{Size: int64(len(content)), SHA256: sha256.Sum256(content), Body: io.NopCloser(bytes.NewReader(content))}, nil
		}}
	}
	l := launch("a")
	l.Inject = []isolation.Injection{file("/opt/big", big), file("/etc/app/empty", nil)}
	l.Env = map[string]string{"PRICE": "$(HOME) $$"}
	in := e.prepare(t, l)
	files, err := e.c.Files(e.pod(t))
	if err != nil || !bytes.Equal(files["/opt/big"], big) || files["/etc/app/empty"] == nil || len(files["/etc/app/empty"]) != 0 {
		t.Errorf("files %d, %v", len(files["/opt/big"]), err)
	}
	if n := len(e.c.Paths("/work/configmaps/" + e.name(l) + "-f")); n != 5 {
		t.Errorf("%d ConfigMaps", n)
	}
	if err := in.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Run("over the limit", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, kubernetes.WithInjectionLimit(10))
		l := launch("b")
		l.Inject = []isolation.Injection{file("/a", []byte("123456")), file("/b", []byte("123456"))}
		if _, err := e.platform.Prepare(t.Context(), l); !errors.Is(err, kubernetes.ErrInvalidLaunch) || len(e.leftovers()) != 0 {
			t.Errorf("Prepare = %v", err)
		}
	})
}

// Removal and Sweep never touch what the platform did not make, whatever its
// labels say.
func TestForgedLabels(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	l := launch("a")
	in := e.prepare(t, l)
	made := e.c.Get("/api/v1/namespaces/work/configmaps/" + e.name(l))
	meta := fakecluster.Map(made, "metadata")
	forged := []string{}
	for _, name := range []string{"precious", e.name(l) + "-other"} {
		path := "/api/v1/namespaces/work/configmaps/" + name
		e.c.Put(path, fakecluster.Object{"metadata": fakecluster.Object{
			"name": name, "labels": meta["labels"], "annotations": meta["annotations"],
		}})
		forged = append(forged, path)
	}
	path := "/api/v1/namespaces/work/pods/victim"
	e.c.Put(path, fakecluster.Object{"metadata": fakecluster.Object{
		"name": "victim", "labels": fakecluster.Object{
			"go-x-workload/prefix": "gox", "go-x-workload/instance": e.name(l), "go-x-workload/part": "workload",
		},
	}})
	forged = append(forged, path)
	if err := in.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	restarted := platformOn(t, e.c, e.gw, e.network)
	if n, err := restarted.Sweep(t.Context(), func(string, int64) bool { return false }); n != 0 || err != nil {
		t.Errorf("Sweep = %d, %v", n, err)
	}
	for _, path := range forged {
		if e.c.Get(path) == nil {
			t.Errorf("%s was removed", path)
		}
	}
}

func TestCallerCode(t *testing.T) {
	t.Parallel()
	misbehaves := map[string]func(ctx context.Context) error{
		"fails":  func(context.Context) error { return errors.New("no") },
		"panics": func(context.Context) error { panic("no") },
		"exits":  func(context.Context) error { runtime.Goexit(); return nil },
		"blocks": func(ctx context.Context) error { <-ctx.Done(); time.Sleep(50 * time.Millisecond); return nil },
	}
	for name, f := range misbehaves {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, what := range []string{"attach", "admit"} {
				e := newEnv(t, kubernetes.WithCallTimeout(3*time.Second))
				e.gw.failing(what, f)
				if _, err := e.platform.Prepare(t.Context(), launch("a")); !errors.Is(err, kubernetes.ErrCaller) {
					t.Errorf("%s: Prepare = %v", what, err)
				}
				if left := e.leftovers(); len(left) != 0 {
					t.Errorf("%s: left %v", what, left)
				}
			}
			e := newEnv(t, kubernetes.WithCallTimeout(3*time.Second))
			in := e.running(t, launch("a"))
			e.gw.failing("detach", f)
			if err := in.Close(t.Context()); !errors.Is(err, kubernetes.ErrCaller) {
				t.Errorf("Close = %v", err)
			}
			if pods := e.c.Paths("/work/pods/"); len(pods) != 0 {
				t.Errorf("the Pod stays: %v", pods)
			}
			n, err := platformOn(t, e.c, e.gw, e.network, kubernetes.WithCallTimeout(3*time.Second)).
				Sweep(t.Context(), func(string, int64) bool { panic("keep") })
			if n != 0 || !errors.Is(err, kubernetes.ErrCaller) || len(e.leftovers()) == 0 {
				t.Errorf("Sweep with a keep that panics = %d, %v", n, err)
			}
		})
	}
}

func TestInvalidLaunch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	open := func(context.Context, isolation.Target) (isolation.Blob, error) {
		return isolation.Blob{Size: 1, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	inject := func(paths ...string) (out []isolation.Injection) {
		for _, p := range paths {
			out = append(out, isolation.Injection{Path: p, Open: open})
		}
		return out
	}
	tests := map[string]func(*isolation.Launch){
		"no ID":               func(l *isolation.Launch) { l.ID = "" },
		"ID not UTF-8":        func(l *isolation.Launch) { l.ID = "\xff" },
		"negative generation": func(l *isolation.Launch) { l.Generation = -1 },
		"no image":            func(l *isolation.Launch) { l.Image = "" },
		"subnet":              func(l *isolation.Launch) { l.Subnet = netip.MustParsePrefix("10.0.0.0/24") },
		"relative directory":  func(l *isolation.Launch) { l.WorkDir = "a" },
		"named user":          func(l *isolation.Launch) { l.User = "app" },
		"root":                func(l *isolation.Launch) { l.User = "0:5" },
		"port 0":              func(l *isolation.Launch) { l.Ports = []uint16{0} },
		"port 53 with DNS":    func(l *isolation.Launch) { l.Ports = []uint16{53} },
		"too many ports": func(l *isolation.Launch) {
			l.Ports = []uint16{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17}
		},
		"variable name": func(l *isolation.Launch) { l.Env = map[string]string{"a=b": ""} },
		"wrap without command": func(l *isolation.Launch) {
			l.Command, l.Wrap = nil, []string{"/init"}
		},
		"relative injection": func(l *isolation.Launch) { l.Inject = inject("a") },
		"unclean injection":  func(l *isolation.Launch) { l.Inject = inject("/a/../b") },
		"injection as root":  func(l *isolation.Launch) { l.Inject = inject("/") },
		"overlapping":        func(l *isolation.Launch) { l.Inject = inject("/a", "/a/b") },
		"twice":              func(l *isolation.Launch) { l.Inject = inject("/a", "/a") },
		"copy":               func(l *isolation.Launch) { l.Inject = []isolation.Injection{{Path: "/a", Copy: true, Open: open}} },
		"no content":         func(l *isolation.Launch) { l.Inject = []isolation.Injection{{Path: "/a"}} },
		"content cut short":  func(l *isolation.Launch) { l.Inject = inject("/a") },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := launch("a")
			change(&l)
			if _, err := e.platform.Prepare(t.Context(), l); !errors.Is(err, kubernetes.ErrInvalidLaunch) {
				t.Errorf("Prepare = %v", err)
			}
		})
	}
}

// An empty list of ports is not the default: it is refused before anything is
// created, and nil still means 80 and 443.
func TestEmptyPorts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	l := launch("a")
	l.Ports = []uint16{}
	if _, err := e.platform.Prepare(t.Context(), l); !errors.Is(err, kubernetes.ErrInvalidLaunch) {
		t.Fatalf("Prepare with no port = %v", err)
	}
	if left := e.leftovers(); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
	l.Ports = nil
	e.prepare(t, l)
	attached, _ := e.gw.attachment("a/1")
	var ports []uint16
	for _, forward := range attached.Ports {
		if !forward.UDP {
			ports = append(ports, forward.Service)
		}
	}
	slices.Sort(ports)
	if !slices.Equal(ports, []uint16{53, 80, 443}) {
		t.Errorf("ports of a nil list = %v", ports)
	}
}

func TestInvalidOptions(t *testing.T) {
	t.Parallel()
	good := kubernetes.Gateway{
		Namespace: "gw", Selector: map[string]string{"app": "gateway"},
		FirstPort: 31000, LastPort: 31999, ClosedPort: 9999, Controller: &gateway{},
	}
	ns := kubernetes.Namespaces{Workload: "work", Control: "ctl"}
	n := other{}
	build := func(gw kubernetes.Gateway, ns kubernetes.Namespaces, helper string, opts ...kubernetes.Option) error {
		_, err := kubernetes.New(kubernetes.API{URL: "https://cluster.example.com"}, gw, ns, n, helper, opts...)
		return err
	}
	if err := build(good, ns, "h"); err != nil {
		t.Fatalf("New = %v", err)
	}
	gw := func(change func(*kubernetes.Gateway)) kubernetes.Gateway {
		g := good
		change(&g)
		return g
	}
	errs := map[string]error{
		"no namespace":  build(gw(func(g *kubernetes.Gateway) { g.Namespace = "" }), ns, "h"),
		"no selector":   build(gw(func(g *kubernetes.Gateway) { g.Selector = nil }), ns, "h"),
		"low port":      build(gw(func(g *kubernetes.Gateway) { g.FirstPort = 80 }), ns, "h"),
		"empty range":   build(gw(func(g *kubernetes.Gateway) { g.LastPort = 30000 }), ns, "h"),
		"no closed":     build(gw(func(g *kubernetes.Gateway) { g.ClosedPort = 0 }), ns, "h"),
		"closed inside": build(gw(func(g *kubernetes.Gateway) { g.ClosedPort = 31000 }), ns, "h"),
		"no controller": build(gw(func(g *kubernetes.Gateway) { g.Controller = nil }), ns, "h"),
		"same spaces":   build(good, kubernetes.Namespaces{Workload: "work", Control: "work"}, "h"),
		"gateway space": build(good, kubernetes.Namespaces{Workload: "gw", Control: "ctl"}, "h"),
		"host space":    build(good, ns, "h", kubernetes.WithHostControl("work")),
		"path":          build(good, kubernetes.Namespaces{Workload: "../x", Control: "ctl"}, "h"),
		"no helper":     build(good, ns, ""),
		"nil option":    build(good, ns, "h", nil),
		"prefix":        build(good, ns, "h", kubernetes.WithNamePrefix("1a")),
		"interval":      build(good, ns, "h", kubernetes.WithCheckInterval(0)),
		"gate":          build(good, ns, "h", kubernetes.WithGateTimeout(-1)),
		"rounds":        build(good, ns, "h", kubernetes.WithRounds(1)),
		"call":          build(good, ns, "h", kubernetes.WithCallTimeout(0)),
		"lost":          build(good, ns, "h", kubernetes.WithLostAfter(0)),
		"stop":          build(good, ns, "h", kubernetes.WithStopTimeout(0)),
		"log":           build(good, ns, "h", kubernetes.WithLogLimit(0)),
		"injection":     build(good, ns, "h", kubernetes.WithInjectionLimit(0)),
		"clock":         build(good, ns, "h", kubernetes.WithClock(nil)),
		"canary":        build(good, ns, "h", kubernetes.WithCanary(netip.AddrPort{})),
		"image info":    build(good, ns, "h", kubernetes.WithImageInfo(nil)),
		"node selector": build(good, ns, "h", kubernetes.WithNodeSelector(map[string]string{"kubernetes.io/os": "x"})),
		"runtime class": build(good, ns, "h", kubernetes.WithRuntimeClass("A B")),
		"resources":     build(good, ns, "h", kubernetes.WithResources(kubernetes.Resources{CPU: "lots"})),
	}
	for name, err := range errs {
		if !errors.Is(err, kubernetes.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
