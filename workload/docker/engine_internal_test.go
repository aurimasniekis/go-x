package docker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

func decodeProfile(t *testing.T, content string) map[string]any {
	t.Helper()
	var profile map[string]any
	if err := json.Unmarshal([]byte(content), &profile); err != nil {
		t.Fatal(err)
	}
	return profile
}

// The profile of the platform is that of its source with one change:
// socketcall answers ENOSYS.
func TestSeccompProfile(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256(seccompSource)
	if got := hex.EncodeToString(sum[:]); got != seccompSHA256 {
		t.Fatalf("seccomp/default.json has the checksum %s, not that of %s", got, seccompRelease)
	}
	source := decodeProfile(t, string(seccompSource))

	unchanged, err := seccompProfile(true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decodeProfile(t, unchanged), source) {
		t.Error("the profile that allows 32-bit sockets is not Docker's")
	}

	strict, err := seccompProfile(false)
	if err != nil {
		t.Fatal(err)
	}
	profile := decodeProfile(t, strict)
	rules, _ := profile["syscalls"].([]any)
	added, _ := rules[len(rules)-1].(map[string]any)
	want := map[string]any{"names": []any{"socketcall"}, "action": "SCMP_ACT_ERRNO", "errnoRet": 38.0}
	if !reflect.DeepEqual(added, want) {
		t.Errorf("the added rule is %v", added)
	}
	// Without it and with socketcall back where it was, it is the source.
	original, _ := source["syscalls"].([]any)
	if len(rules) != len(original)+1 {
		t.Fatalf("%d rules, the source has %d", len(rules), len(original))
	}
	removed := 0
	for i := range original {
		was, _ := original[i].(map[string]any)
		is, _ := rules[i].(map[string]any)
		names, _ := was["names"].([]any)
		if slices.Contains(names, any("socketcall")) {
			removed++
			if was["action"] != "SCMP_ACT_ALLOW" || was["args"] != nil {
				t.Errorf("the source allows socketcall otherwise: %v", was["action"])
			}
			was["names"] = slices.DeleteFunc(names, func(n any) bool { return n == "socketcall" })
		}
		if !reflect.DeepEqual(was, is) {
			t.Errorf("rule %d differs", i)
		}
	}
	if removed != 1 {
		t.Errorf("socketcall was in %d rules", removed)
	}

	// No rule allows a vsock socket: every one for socket names a family, or
	// the families below one.
	const vsock = 40
	for _, r := range rules {
		rule, _ := r.(map[string]any)
		names, _ := rule["names"].([]any)
		if !slices.Contains(names, any("socket")) {
			continue
		}
		args, _ := rule["args"].([]any)
		if len(args) != 1 {
			t.Fatalf("a rule for socket without one condition: %v", rule)
		}
		condition, _ := args[0].(map[string]any)
		value, _ := condition["value"].(float64)
		switch condition["op"] {
		case "SCMP_CMP_EQ":
			if value == vsock {
				t.Error("vsock is allowed")
			}
		case "SCMP_CMP_LT":
			if value > vsock {
				t.Error("vsock is allowed")
			}
		default:
			t.Errorf("a condition that this test does not know: %v", condition)
		}
	}
}

// Neither profile lets io_uring be set up or used, on any architecture: it can
// create a vsock socket without the system call for sockets.
func TestSeccompRefusesIOURing(t *testing.T) {
	t.Parallel()
	for _, content := range []string{must(seccompProfile(false)), must(seccompProfile(true))} {
		profile := decodeProfile(t, content)
		if profile["defaultAction"] != "SCMP_ACT_ERRNO" {
			t.Errorf("default action %v", profile["defaultAction"])
		}
		rules, _ := profile["syscalls"].([]any)
		for _, r := range rules {
			rule, _ := r.(map[string]any)
			names, _ := rule["names"].([]any)
			for _, name := range []string{"io_uring_setup", "io_uring_enter", "io_uring_register"} {
				if slices.Contains(names, any(name)) {
					t.Errorf("a rule names %s: %v", name, rule["action"])
				}
			}
		}
	}
}

// Every container of a workload has the profile, a limit on its processes and
// a bounded log, and only the workload a limit on memory.
func TestContainerSettings(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	prepare(t, f.platform(t, WithMemoryLimit(64<<20), WithLogSize(1<<20)), testLaunch("a"))
	f.locked(func() {
		for _, c := range f.containers {
			h := c.spec.HostConfig
			if !slices.Contains(h.SecurityOpt, "seccomp="+must(seccompProfile(false))) {
				t.Errorf("%s has no profile", c.name)
			}
			if h.PidsLimit == nil || *h.PidsLimit != DefaultProcessLimit {
				t.Errorf("%s has no limit on processes", c.name)
			}
			if h.LogConfig == nil || h.LogConfig.Type != "json-file" || h.LogConfig.Config["max-size"] != "1048576" {
				t.Errorf("%s: log %+v", c.name, h.LogConfig)
			}
			memory := int64(0)
			if roleOf(c.name) == "workload" {
				memory = 64 << 20
			}
			if h.Memory != memory || h.MemorySwap != memory {
				t.Errorf("%s: memory %d and %d", c.name, h.Memory, h.MemorySwap)
			}
		}
	})
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestEngineLimits(t *testing.T) {
	t.Parallel()
	without := func(t *testing.T) *fakeEngine {
		t.Helper()
		f := newFake(t)
		f.locked(func() { f.info.PidsLimit, f.info.MemoryLimit = false, false })
		return f
	}
	t.Run("the default is left out", func(t *testing.T) {
		t.Parallel()
		f := without(t)
		p := f.platform(t)
		prepare(t, p, testLaunch("a"))
		f.locked(func() {
			if h := f.role("workload", "a", 1).spec.HostConfig; h.PidsLimit != nil {
				t.Errorf("a limit of %d", *h.PidsLimit)
			}
		})
		c, err := p.Capabilities(t.Context())
		if err != nil || c.Features["limit.processes"] || len(c.Notes) == 0 {
			t.Errorf("Capabilities = %+v, %v", c, err)
		}
	})
	for name, option := range map[string]Option{
		"processes": WithProcessLimit(10), "memory": WithMemoryLimit(64 << 20),
	} {
		t.Run(name+" asked for", func(t *testing.T) {
			t.Parallel()
			f := without(t)
			_, err := f.platform(t, option).Prepare(t.Context(), testLaunch("a"))
			if !errors.As(err, new(*isolation.RefusedError)) {
				t.Errorf("error = %v", err)
			}
			wantNothingLeft(t, f)
		})
	}
}

// With 32-bit sockets allowed, host.no_vsock is partial and has to be waived.
func Test32BitSockets(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t, With32BitSockets())
	report, err := p.Validate(t.Context(), allowed())
	wantRefused(t, err, isolation.NoVsock)
	if finding := findingOf(report, isolation.NoVsock); finding.Level != isolation.Partial {
		t.Errorf("finding = %+v", finding)
	}
	l := testLaunch("a")
	l.Profile.Waive[isolation.NoVsock] = "a 32-bit program"
	prepare(t, p, l)
	f.locked(func() {
		h := f.role("workload", "a", 1).spec.HostConfig
		if !slices.Contains(h.SecurityOpt, "seccomp="+must(seccompProfile(true))) {
			t.Error("another profile")
		}
	})
}

// Until a probe tries a bound socket, network.no_host is partial, with the
// reason.
func TestNoHostIsPartial(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	report, err := f.platform(t).Validate(t.Context(), isolation.Profile{})
	wantRefused(t, err, isolation.NoHost)
	finding := findingOf(report, isolation.NoHost)
	if finding.Level != isolation.Partial || !strings.Contains(finding.Detail, "rp_filter") {
		t.Errorf("finding = %+v", finding)
	}
	f.locked(func() { f.reachable["route-host"] = true })
	report, _ = f.platform(t).Validate(t.Context(), allowed())
	if finding := findingOf(report, isolation.NoHost); finding.Level != isolation.Missing {
		t.Errorf("with a route to the host: %+v", finding)
	}
}

// Settings that the platform did not ask for are refused, also those that it
// does not know, whatever a profile waives.
func TestReadBackSettings(t *testing.T) {
	t.Parallel()
	change := func(role string, edit func(*containerInspect)) func(*fakeEngine) {
		return func(f *fakeEngine) {
			f.tamper = func(r string, o any) {
				if c, ok := o.(*containerInspect); ok && r == role {
					edit(c)
				}
			}
		}
	}
	extra := func(role, name string, value any) func(*fakeEngine) {
		return func(f *fakeEngine) { f.extra = map[string]map[string]any{role: {name: value}} }
	}
	tests := map[string]func(*fakeEngine){
		"an unknown setting": extra("workload", "OomScoreAdj", -1000),
		"a new setting":      extra("holder", "SomethingNew", "on"),
		"an unknown list":    extra("relay", "Annotations", map[string]string{"a": "b"}),
		"another runtime":    change("workload", func(c *containerInspect) { c.HostConfig.Runtime = "kata" }),
		"no masked paths":    change("workload", func(c *containerInspect) { c.HostConfig.MaskedPaths = nil }),
		"no read-only paths": change("holder", func(c *containerInspect) { c.HostConfig.ReadonlyPaths = []string{} }),
		"a group":            change("workload", func(c *containerInspect) { c.HostConfig.GroupAdd = []string{"0"} }),
		"another user":       change("workload", func(c *containerInspect) { c.Config.User = "0" }),
		"a helper as root":   change("relay", func(c *containerInspect) { c.Config.User = "" }),
		"tmpfs":              change("workload", func(c *containerInspect) { c.HostConfig.Tmpfs = map[string]string{"/t": ""} }),
		"a tmpfs mount": change("workload", func(c *containerInspect) {
			c.Mounts = append(c.Mounts, mountPoint{Type: "tmpfs", Destination: "/t"})
		}),
		"a holder sysctl": change("holder", func(c *containerInspect) {
			c.HostConfig.Sysctls = map[string]string{"net.ipv4.ip_forward": "1"}
		}),
		"a workload sysctl": change("workload", func(c *containerInspect) {
			c.HostConfig.Sysctls = map[string]string{"kernel.msgmax": "1"}
		}),
		"one more relay sysctl": change("relay", func(c *containerInspect) {
			c.HostConfig.Sysctls["net.ipv4.conf.all.route_localnet"] = "1"
		}),
		"no profile": change("workload", func(c *containerInspect) {
			c.HostConfig.SecurityOpt = []string{"no-new-privileges"}
		}),
		"another profile": change("workload", func(c *containerInspect) {
			c.HostConfig.SecurityOpt = []string{"no-new-privileges", "seccomp={}"}
		}),
		"no process limit":          change("workload", func(c *containerInspect) { c.HostConfig.PidsLimit = nil }),
		"another log driver":        change("workload", func(c *containerInspect) { c.HostConfig.LogConfig.Type = "syslog" }),
		"endless log":               change("relay", func(c *containerInspect) { c.HostConfig.LogConfig.Config = nil }),
		"a memory limit of another": change("workload", func(c *containerInspect) { c.HostConfig.Memory = 1 }),
		"holder search domains":     change("holder", func(c *containerInspect) { c.HostConfig.DNSSearch = []string{"lan"} }),
		"the relay's volume": change("workload", func(c *containerInspect) {
			relay := strings.TrimSuffix(strings.TrimPrefix(c.Name, "/"), "-workload") + "-relay"
			c.Mounts = append(c.Mounts, mountPoint{Type: "volume", Name: relay, Destination: "/data"})
		}),
		"the files volume as a volume of the image": change("workload", func(c *containerInspect) {
			files := strings.TrimSuffix(strings.TrimPrefix(c.Name, "/"), "-workload") + "-files"
			c.Mounts = append(c.Mounts, mountPoint{Type: "volume", Name: files, Destination: "/data"})
		}),
		"a network option": func(f *fakeEngine) {
			f.tamper = func(_ string, o any) {
				if n, ok := o.(*networkInspect); ok {
					n.Options["com.docker.network.bridge.trusted_host_interfaces"] = "eth0"
				}
			}
		},
	}
	for name, tamper := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.changeImage(workImage, func(img *imageInspect) {
				img.Config.Volumes = map[string]struct{}{"/data": {}}
			})
			p := f.platform(t)
			if _, err := p.Validate(t.Context(), allowed()); err != nil {
				t.Fatal(err)
			}
			f.locked(func() { tamper(f) })
			l := testLaunch("a")
			for _, g := range isolation.Guarantees() {
				l.Profile.Waive[g] = "the test waives it"
			}
			_, err := p.Prepare(t.Context(), l)
			if !errors.As(err, new(*isolation.RefusedError)) {
				t.Errorf("error = %v", err)
			}
			wantNothingLeft(t, f)
		})
	}
}

// Settings that the engine fills in by itself are accepted.
func TestHarmlessSettings(t *testing.T) {
	t.Parallel()
	var h inspectedHost
	err := json.Unmarshal([]byte(`{"ShmSize":67108864,"ConsoleSize":[0,0],"Ulimits":[{"Name":"nofile"}],
		"OomScoreAdj":0,"OomKillDisable":null,"Init":false,"Cgroup":"","Annotations":{},"Dns":["10.0.0.2"],
		"NetworkMode":"bridge","Links":null}`), &h)
	if err != nil || len(h.others) != 0 || h.NetworkMode != "bridge" || len(h.DNS) != 1 {
		t.Errorf("%v, %+v", err, h)
	}
}
