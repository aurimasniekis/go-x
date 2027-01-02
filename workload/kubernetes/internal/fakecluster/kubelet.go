package fakecluster

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
)

const tick = 10 * time.Millisecond

type kubelet struct {
	stop      context.CancelFunc
	addresses []string
	logs      map[string][]byte
	exit      chan int
}

type logWriter struct {
	c    *Cluster
	k    *kubelet
	name string
}

func (w logWriter) Write(p []byte) (int, error) {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()
	if w.name == "gate" && w.c.GateSaid != nil {
		w.c.GateSaid(w.c)
	}
	w.k.logs[w.name] = append(w.k.logs[w.name], p...)
	return len(p), nil
}

// later removes a Pod after a moment, as a kubelet that stops it.
func (c *Cluster) later(path, uid string, after time.Duration) {
	if c.closed {
		return
	}
	c.running.Go(func() {
		select {
		case <-time.After(after):
		case <-c.stopping:
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if o := c.objects[path]; o != nil && Text(o, "metadata", "uid") == uid {
			c.remove(path)
		}
	})
}

// run starts the containers of a new Pod. The caller holds mu.
func (c *Cluster) run(path string, o Object) {
	ctx, cancel := context.WithCancel(context.Background())
	k := &kubelet{stop: cancel, logs: map[string][]byte{}, exit: make(chan int, 1)}
	uid := Text(o, "metadata", "uid")
	c.pods[uid] = k
	c.running.Go(func() { c.pod(ctx, path, normal(o), k) })
}

func containers(o Object, key string) []Object {
	spec, _ := o["spec"].(Object)
	list, _ := spec[key].([]any)
	var out []Object
	for _, v := range list {
		if m, ok := v.(Object); ok {
			out = append(out, m)
		}
	}
	return out
}

func command(container Object) []string {
	list, _ := container["command"].([]any)
	var out []string
	for _, v := range list {
		s, _ := v.(string)
		// What the kubelet does with "$$".
		out = append(out, strings.ReplaceAll(s, "$$", "$"))
	}
	return out
}

func flag(args []string, name string) string {
	if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func excluded(o Object) []string {
	data, _ := json.Marshal(o["spec"])
	var s struct {
		Affinity struct {
			NodeAffinity struct {
				Required struct {
					Terms []struct {
						Fields []struct {
							Values []string `json:"values"`
						} `json:"matchFields"`
					} `json:"nodeSelectorTerms"`
				} `json:"requiredDuringSchedulingIgnoredDuringExecution"`
			} `json:"nodeAffinity"`
		} `json:"affinity"`
	}
	_ = json.Unmarshal(data, &s)
	var out []string
	for _, t := range s.Affinity.NodeAffinity.Required.Terms {
		for _, f := range t.Fields {
			out = append(out, f.Values...)
		}
	}
	return out
}

// state sets the state of a container of the Pod, if it is still there.
func (c *Cluster) state(path, uid, list, name string, state Object) {
	c.Change(path, func(o Object) {
		if Text(o, "metadata", "uid") != uid {
			return
		}
		status := Map(o, "status")
		entries, _ := status[list].([]any)
		entry := Object{"name": name, "state": state}
		for i, e := range entries {
			if m, ok := e.(Object); ok && m["name"] == name {
				entries[i] = entry
				return
			}
		}
		status[list] = append(entries, entry)
	})
}

func running() Object { return Object{"running": Object{}} }

func terminated(code int) Object { return Object{"terminated": Object{"exitCode": code}} }

// schedule gives the Pod a node and addresses.
func (c *Cluster) schedule(path string, o Object, k *kubelet) (node string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stored := c.objects[path]
	if stored == nil || Text(stored, "metadata", "uid") != Text(o, "metadata", "uid") {
		return "", false
	}
	node = "n1"
	if slices.Contains(excluded(o), node) {
		node = "n2"
	}
	if pinned := Text(o, "spec", "nodeName"); pinned != "" {
		node = pinned
	}
	host := map[string]string{"n1": "172.18.0.2", "n2": "172.18.0.3"}[node]
	var ips []string
	spec, _ := o["spec"].(Object)
	switch {
	case spec["hostNetwork"] == true:
		ips = []string{host}
	case len(c.free) >= 2:
		ips, c.free = slices.Clone(c.free[len(c.free)-2:]), c.free[:len(c.free)-2]
		k.addresses = ips
	default:
		c.serial++
		ips = []string{fmt.Sprintf("10.244.%d.%d", c.serial/200, c.serial%200+10), fmt.Sprintf("fd00:10:244::%x", c.serial+256)}
		k.addresses = ips
	}
	Map(stored, "spec")["nodeName"] = node
	if c.TopologyLabels {
		for _, key := range []string{"topology.kubernetes.io/zone", "topology.kubernetes.io/region"} {
			if n := c.objects["/api/v1/nodes/"+node]; n != nil {
				if v := Labels(n, "metadata", "labels")[key]; v != "" {
					Map(Map(stored, "metadata"), "labels")[key] = v
				}
			}
		}
	}
	var list []any
	for _, ip := range ips {
		list = append(list, Object{"ip": ip})
	}
	status := Map(stored, "status")
	status["phase"], status["podIPs"], status["hostIPs"] = "Pending", list, []any{Object{"ip": host}}
	c.touch(path, stored)
	return node, true
}

func (c *Cluster) phase(path, uid, phase string) {
	c.Change(path, func(o Object) {
		if Text(o, "metadata", "uid") == uid {
			Map(o, "status")["phase"] = phase
		}
	})
}

var errFake = errors.New("fake cluster")

func wrap(err error) error { return fmt.Errorf("%w: %w", errFake, err) }

// assemble runs the real init container over the ConfigMaps of the Pod.
func (c *Cluster) assemble(namespace string, o Object) (map[string][]byte, error) {
	dir, err := os.MkdirTemp("", "assemble")
	if err != nil {
		return nil, wrap(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	from, to := filepath.Join(dir, "chunks"), filepath.Join(dir, "files")
	if err := os.MkdirAll(from, 0o700); err != nil {
		return nil, wrap(err)
	}
	if err := os.MkdirAll(to, 0o700); err != nil {
		return nil, wrap(err)
	}
	data, _ := json.Marshal(o["spec"])
	var spec struct {
		Volumes []struct {
			Name      string
			Projected struct {
				Sources []struct{ ConfigMap struct{ Name string } }
			}
		}
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, wrap(err)
	}
	for _, v := range spec.Volumes {
		for _, s := range v.Projected.Sources {
			m := c.Get("/api/v1/namespaces/" + namespace + "/configmaps/" + s.ConfigMap.Name)
			if m == nil {
				return nil, fmt.Errorf("%w: no ConfigMap %s", errFake, s.ConfigMap.Name)
			}
			for k, v := range Labels(m, "data") {
				if err := os.WriteFile(filepath.Join(from, k), []byte(v), 0o600); err != nil {
					return nil, wrap(err)
				}
			}
			for k, v := range Labels(m, "binaryData") {
				content, err := base64.StdEncoding.DecodeString(v)
				if err != nil {
					return nil, wrap(err)
				}
				if err := os.WriteFile(filepath.Join(from, k), content, 0o600); err != nil {
					return nil, wrap(err)
				}
			}
		}
	}
	var stderr bytes.Buffer
	if code := gate.Main(context.Background(), []string{gate.RoleAssemble, "--from", from, "--to", to},
		func(string) string { return "" }, io.Discard, &stderr); code != 0 {
		return nil, fmt.Errorf("%w: assemble: %s", errFake, stderr.String())
	}
	files := map[string][]byte{}
	for _, container := range containers(o, "containers") {
		mounts, _ := container["volumeMounts"].([]any)
		for _, v := range mounts {
			m, _ := v.(Object)
			content, err := os.ReadFile(filepath.Join(to, Text(m, "subPath")))
			if err != nil {
				return nil, wrap(err)
			}
			files[Text(m, "mountPath")] = content
		}
	}
	return files, nil
}

// Files are the injected files that the workload of a Pod sees.
func (c *Cluster) Files(path string) (map[string][]byte, error) {
	o := c.Get(path)
	if o == nil {
		return nil, fmt.Errorf("%w: no Pod %s", errFake, path)
	}
	return c.assemble(strings.Split(path, "/")[4], o)
}

// Exit ends the workload of a Pod.
func (c *Cluster) Exit(path string, code int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := c.objects[path]
	if o == nil {
		return false
	}
	k := c.pods[Text(o, "metadata", "uid")]
	if k == nil {
		return false
	}
	k.exit <- code
	return true
}

// Evict ends a Pod as the kubelet does when the node runs short.
func (c *Cluster) Evict(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := c.objects[path]
	if o == nil {
		return
	}
	if k := c.pods[Text(o, "metadata", "uid")]; k != nil {
		k.stop()
	}
	status := Map(o, "status")
	status["phase"], status["reason"] = "Failed", "Evicted"
	status["containerStatuses"] = []any{Object{"name": "workload", "state": terminated(137)}}
	c.touch(path, o)
}

// Started reports whether the workload of a generation ever ran.
func (c *Cluster) Started(instance string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.started[instance] > 0
}

func (c *Cluster) pod(ctx context.Context, path string, o Object, k *kubelet) {
	uid := Text(o, "metadata", "uid")
	namespace := strings.Split(path, "/")[4]
	node, ok := c.schedule(path, o, k)
	if !ok {
		return
	}
	_ = node
	main := containers(o, "containers")[0]
	name := Text(main, "name")
	args := command(main)
	switch {
	case name == "workload":
		c.workload(ctx, path, namespace, o, k)
	case len(args) > 1 && args[1] == gate.RoleCanary:
		c.canary(path, uid, name, o, args, k)
	case len(args) > 1 && args[1] == gate.RoleControl:
		c.phase(path, uid, "Running")
		c.state(path, uid, "containerStatuses", name, running())
		env, _ := main["env"].([]any)
		first, _ := env[0].(Object)
		c.control(ctx, uid, path, strings.ReplaceAll(Text(first, "value"), "$$", "$"), logWriter{c, k, name})
	default:
		c.phase(path, uid, "Running")
		c.state(path, uid, "containerStatuses", name, running())
	}
}

// canary listens as the canary of the platform does, on a port of its own.
func (c *Cluster) canary(path, uid, name string, o Object, args []string, k *kubelet) {
	c.phase(path, uid, "Running")
	c.state(path, uid, "containerStatuses", name, running())
	c.mu.Lock()
	defer c.mu.Unlock()
	c.serial++
	c.Canaries = append(c.Canaries, o)
	var listening []string
	for host := range strings.SplitSeq(flag(args, "--listen"), ",") {
		listening = append(listening, net.JoinHostPort(host, strconv.Itoa(30000+c.serial)))
	}
	line, _ := json.Marshal(gate.Listening{Listening: listening})
	k.logs[name] = append(line, '\n')
}

func (c *Cluster) workload(ctx context.Context, path, namespace string, o Object, k *kubelet) {
	uid := Text(o, "metadata", "uid")
	var start Object
	for _, init := range containers(o, "initContainers") {
		name := Text(init, "name")
		if name == "assemble" {
			if _, err := c.assemble(namespace, o); err != nil { //nolint:contextcheck // a local step
				c.state(path, uid, "initContainerStatuses", name, terminated(1))
				c.phase(path, uid, "Failed")
				return
			}
			c.state(path, uid, "initContainerStatuses", name, terminated(0))
			continue
		}
		start = init
	}
	args := command(start)
	rounds, _ := strconv.Atoi(flag(args, "--rounds"))
	deadline, _ := time.ParseDuration(flag(args, "--deadline"))
	c.state(path, uid, "initContainerStatuses", "gate", running())
	// What the kubelet saw of the annotation and what its file shows.
	seen, shown, writes := "", "", 0
	err := gate.Run(ctx, gate.Config{
		Rounds: rounds, Deadline: deadline, Interval: tick, UID: uid,
		Read: func() (gate.Input, bool, error) {
			// The downward API: the annotation, as a file.
			stored := c.Get(path)
			if stored == nil {
				return gate.Input{}, false, nil
			}
			text := Labels(stored, "metadata", "annotations")["go-x-workload/gate"]
			if text != seen {
				seen = text
				writes++
				c.mu.Lock()
				missed := slices.Contains(c.MissWrites, writes)
				c.mu.Unlock()
				if !missed {
					shown = text
				}
			}
			if shown == "" {
				return gate.Input{}, false, nil
			}
			return gate.ParseInput([]byte(shown))
		},
		Probe: c.prober(path), Now: time.Now, Sleep: sleep, Out: logWriter{c, k, "gate"},
		Interfaces: func() ([]string, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			return append([]string{"eth0"}, c.Interfaces...), nil
		},
	})
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		c.state(path, uid, "initContainerStatuses", "gate", terminated(1))
		c.phase(path, uid, "Failed")
		return
	}
	c.state(path, uid, "initContainerStatuses", "gate", terminated(0))
	c.mu.Lock()
	labels := Labels(o, "metadata", "labels")
	c.started[labels["go-x-workload/instance"]]++
	k.logs["workload"] = []byte("hello from the workload\n")
	c.mu.Unlock()
	c.phase(path, uid, "Running")
	c.state(path, uid, "containerStatuses", "workload", running())
	select {
	case <-ctx.Done():
	case code := <-k.exit:
		c.state(path, uid, "containerStatuses", "workload", terminated(code))
		c.phase(path, uid, map[bool]string{true: "Succeeded", false: "Failed"}[code == 0])
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return fmt.Errorf("sleep: %w", ctx.Err())
	}
}
