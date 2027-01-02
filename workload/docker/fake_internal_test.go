package docker

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// The fake is an Engine API with just enough of a model of networks for the
// probe to give the answers that the platform's objects would give.

const (
	goodToken    = "good-token-5d1c7a" //nolint:gosec // a made-up token of the fake gateway
	workImage    = "work:1"
	foreignImage = "foreign:1"
	gatewayAt    = "192.0.2.10:8443"
)

type fakeContainer struct {
	id, name string
	spec     containerCreate
	networks map[string]string // network name to address
	status   string            // "created", "running", "exited"
	exit     int
	files    map[string][]byte // absolute path in the root file system
	logs     []byte
	output   []byte        // what a workload wrote, as the frames of the log stream
	more     chan struct{} // closed when output grows
	done     chan struct{} // closed when it ends
}

type fakeNetwork struct {
	id      string
	spec    networkCreate
	created string
}

type fakeVolume struct {
	labels map[string]string
	files  map[string][]byte
	// owner and mode of the root, once an archive has set them.
	owner int
	mode  int64
}

type fakeImageInfo struct {
	inspect imageInspect
}

type fakeEngine struct {
	t      *testing.T
	server *httptest.Server

	mu         sync.Mutex
	next       int
	info       engineInfo
	containers map[string]*fakeContainer // by ID
	networks   map[string]*fakeNetwork   // by name
	volumes    map[string]*fakeVolume
	images     map[string]fakeImageInfo // by reference and by ID
	pullable   map[string]bool
	subscribed []chan event
	streamsEnd chan struct{}
	followsCut chan struct{} // closed to end followed logs alone
	// followEnded is sent to when a followed log ends.
	followEnded chan struct{}
	started     map[string]bool // workload "id/generation" that had a process
	requests    []string

	// What tests change.
	down      bool                   // every request fails
	fail      map[*regexp.Regexp]int // "METHOD /path" to status
	gatewayUp bool
	accepts   map[string]bool // tokens the gateway accepts
	reachable map[string]bool // prohibited targets that are reached anyway
	// kernelVsock says that the kernel of the engine can make vsock sockets.
	kernelVsock bool
	tamper      func(role string, object any)
	probes      []probeSeen
	// gate runs before a request is answered, without the lock.
	gate func(call string)
	// alter changes what a probe gave, with the lock; it is judged again.
	alter func(shared, unfiltered bool, out *probe.Output)
	// extra adds settings to the host configuration of a role.
	extra map[string]map[string]any
	// pipeSilent and pipeExit make a pipe not say that it listens, or end.
	pipeSilent, pipeExit bool
	// pipeRefused is how the engine answers, instead of "create" or "start"
	// of a pipe, that it cannot apply its kernel settings; pipeRefusal is
	// what it says.
	pipeRefused, pipeRefusal string
	// onStart runs when the workload's container starts, with the lock.
	onStart func(workload *fakeContainer)
}

// syncBuffer collects a log that several goroutines write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// probeSeen is a probe that ran.
type probeSeen struct {
	user       string
	shared     bool // in the network namespace of a workload
	unfiltered bool // without a seccomp filter
	timeout    int  // milliseconds for each attempt
	targets    []string
}

func newFake(t *testing.T) *fakeEngine {
	t.Helper()
	f := &fakeEngine{
		t: t,
		info: engineInfo{
			ID: "engine-1", Name: "fake", ServerVersion: "29.8.0", Architecture: "x86_64", OSType: "linux",
			OperatingSystem: "Linux", KernelVersion: "6.8", SecurityOptions: []string{"name=seccomp,profile=builtin"},
			DefaultRuntime: "runc", PidsLimit: true, MemoryLimit: true, SwapLimit: true,
		},
		containers: map[string]*fakeContainer{}, networks: map[string]*fakeNetwork{},
		volumes: map[string]*fakeVolume{}, images: map[string]fakeImageInfo{}, pullable: map[string]bool{},
		streamsEnd: make(chan struct{}), followsCut: make(chan struct{}), followEnded: make(chan struct{}, 16), started: map[string]bool{}, fail: map[*regexp.Regexp]int{},
		gatewayUp: true, kernelVsock: true, accepts: map[string]bool{goodToken: true}, reachable: map[string]bool{},
	}
	f.networks["bridge"] = &fakeNetwork{id: "bridge-id", spec: networkCreate{
		Name: "bridge", Driver: "bridge",
		IPAM: ipam{Config: []ipamConfig{{Subnet: "172.17.0.0/16", Gateway: "172.17.0.1"}}},
	}}
	f.networks["none"] = &fakeNetwork{id: "none-id", spec: networkCreate{Name: "none", Driver: "null", Internal: true}}
	f.addImage(workImage, "amd64", []string{"/entry"}, []string{"serve"})
	f.addImage(foreignImage, "arm64", []string{"/entry"}, nil)
	f.server = httptest.NewServer(f)
	t.Cleanup(func() {
		f.endStreams()
		f.server.Close()
	})
	return f
}

func (f *fakeEngine) addImage(ref, arch string, entrypoint, cmd []string) {
	var img imageInspect
	img.ID = "sha256:" + fmt.Sprintf("%x", sha256.Sum256([]byte(ref)))
	img.Os, img.Architecture = "linux", arch
	img.Config.Entrypoint, img.Config.Cmd = entrypoint, cmd
	f.images[ref] = fakeImageInfo{img}
	f.images[img.ID] = fakeImageInfo{img}
}

// change changes the description of an image.
func (f *fakeEngine) changeImage(ref string, change func(*imageInspect)) {
	f.locked(func() {
		img := f.images[ref]
		change(&img.inspect)
		f.images[ref], f.images[img.inspect.ID] = img, img
	})
}

func (f *fakeEngine) id() string {
	f.next++
	return "c" + strconv.Itoa(f.next)
}

// byName finds a container by a part of its name.
func (f *fakeEngine) role(role, workloadID string, generation int64) *fakeContainer {
	for _, c := range f.containers {
		if strings.HasSuffix(c.name, "-"+role) && c.spec.Labels[labelID] == workloadID &&
			c.spec.Labels[labelGeneration] == strconv.FormatInt(generation, 10) {
			return c
		}
	}
	return nil
}

func roleOf(name string) string { return name[strings.LastIndex(name, "-")+1:] }

func (f *fakeEngine) emit(kind, action, actor string, attributes map[string]string) {
	var ev event
	ev.Type, ev.Action = kind, action
	ev.Actor.ID, ev.Actor.Attributes = actor, attributes
	for _, ch := range f.subscribed {
		select {
		case ch <- ev:
		default:
		}
	}
}

// end stops a container, with the events of that.
func (f *fakeEngine) end(c *fakeContainer, code int) {
	if c.status != "running" {
		return
	}
	c.status, c.exit = "exited", code
	close(c.done)
	f.emit("container", "die", c.id, map[string]string{"exitCode": strconv.Itoa(code)})
}

func (f *fakeEngine) connect(network string, c *fakeContainer, address string) {
	c.networks[network] = address
	f.emit("network", "connect", f.networks[network].id, map[string]string{"container": c.id})
}

func (f *fakeEngine) endStreams() {
	f.mu.Lock()
	defer f.mu.Unlock()
	close(f.streamsEnd)
	f.streamsEnd = make(chan struct{})
	f.subscribed = nil
}

// locked runs change with the lock.
func (f *fakeEngine) locked(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// failOn makes requests fail whose "METHOD /path" matches.
func (f *fakeEngine) failOn(pattern string) (restore func()) {
	re := regexp.MustCompile(pattern)
	f.locked(func() { f.fail[re] = http.StatusInternalServerError })
	return func() { f.locked(func() { delete(f.fail, re) }) }
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func refuse(w http.ResponseWriter, status int, message string) {
	reply(w, status, map[string]string{"message": message})
}

func labelsMatch(labels map[string]string, r *http.Request) bool {
	var filters map[string][]string
	_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters)
	for _, l := range filters["label"] {
		k, v, _ := strings.Cut(l, "=")
		if got, ok := labels[k]; !ok || got != v {
			return false
		}
	}
	return true
}

// ServeHTTP implements the API.
func (f *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, apiVersion)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return // the client gave up
	}
	call := r.Method + " " + path
	if name := r.URL.Query().Get("name"); name != "" {
		call += "?" + roleOf(name)
	}
	f.mu.Lock()
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		gate(call)
	}
	if strings.HasSuffix(path, "/logs") && r.URL.Query().Get("follow") != "" {
		f.follow(w, r, call, strings.Split(path, "/")[2])
		return
	}
	if r.Method == http.MethodGet && path == "/events" {
		f.events(w, r)
		return
	}
	if strings.HasSuffix(path, "/wait") {
		f.waitFor(w, r, strings.Split(path, "/")[2])
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, call)
	if f.down {
		refuse(w, http.StatusBadGateway, "the engine is gone")
		return
	}
	for re, status := range f.fail {
		if re.MatchString(call) {
			refuse(w, status, "injected failure")
			return
		}
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch {
	case path == "/info":
		reply(w, 200, f.info)
	case parts[0] == "images":
		f.image(w, r, path, body)
	case parts[0] == "networks":
		f.network(w, r, parts, body)
	case parts[0] == "volumes":
		f.volume(w, r, parts, body)
	case parts[0] == "containers":
		f.container(w, r, parts, body)
	default:
		refuse(w, 404, "no such route")
	}
}

func (f *fakeEngine) events(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	if f.down {
		f.mu.Unlock()
		refuse(w, http.StatusBadGateway, "the engine is gone")
		return
	}
	for re, status := range f.fail {
		if re.MatchString("GET /events") {
			f.mu.Unlock()
			refuse(w, status, "injected failure")
			return
		}
	}
	ch := make(chan event, 100)
	f.subscribed = append(f.subscribed, ch)
	end := f.streamsEnd
	f.mu.Unlock()
	w.WriteHeader(http.StatusOK)
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	flusher.Flush()
	for {
		select {
		case ev := <-ch:
			if err := json.NewEncoder(w).Encode(ev); err != nil {
				return
			}
			flusher.Flush()
		case <-end:
			return
		case <-r.Context().Done():
			return
		}
	}
}

// frame is a part of the log stream of a container.
func frame(stream byte, content []byte) []byte {
	header := [8]byte{stream}
	binary.BigEndian.PutUint32(header[4:], uint32(len(content)))
	return slices.Concat(header[:], content)
}

// write makes a container write to a stream, with the lock.
func (f *fakeEngine) write(c *fakeContainer, stream byte, content string) {
	c.output = append(c.output, frame(stream, []byte(content))...)
	close(c.more)
	c.more = make(chan struct{})
}

// follow streams the output of a container until it ends.
func (f *fakeEngine) follow(w http.ResponseWriter, r *http.Request, call, id string) {
	defer func() {
		select {
		case f.followEnded <- struct{}{}:
		default:
		}
	}()
	f.mu.Lock()
	f.requests = append(f.requests, call+"?follow")
	c := f.containers[id]
	failed, end, cut := f.down || c == nil, f.streamsEnd, f.followsCut
	for re := range f.fail {
		failed = failed || re.MatchString(call+"?follow")
	}
	var done chan struct{}
	if c != nil {
		done = c.done
	}
	f.mu.Unlock()
	if failed {
		refuse(w, 500, "no logs")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	for sent := 0; ; {
		f.mu.Lock()
		next, more, running := slices.Clone(c.output[sent:]), c.more, c.status == "running"
		f.mu.Unlock()
		sent += len(next)
		if _, err := w.Write(next); err != nil {
			return
		}
		flusher.Flush()
		if !running {
			return
		}
		select {
		case <-more:
		case <-done:
		case <-end:
			return
		case <-cut:
			// The stream ends with the workload still running.
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (f *fakeEngine) waitFor(w http.ResponseWriter, r *http.Request, id string) {
	f.mu.Lock()
	c := f.containers[id]
	down, end := f.down, f.streamsEnd
	var done chan struct{}
	if c != nil {
		done = c.done // start replaces it
	}
	f.mu.Unlock()
	if c == nil || down {
		refuse(w, 404, "no such container")
		return
	}
	select {
	case <-done:
	case <-end:
		panic(http.ErrAbortHandler)
	case <-r.Context().Done():
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	reply(w, 200, map[string]int{"StatusCode": c.exit})
}

func (f *fakeEngine) image(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	q := r.URL.Query()
	if path == "/images/create" {
		if src := q.Get("fromSrc"); src == "-" {
			if _, err := tar.NewReader(bytes.NewReader(body)).Next(); err != nil {
				refuse(w, 400, "bad archive")
				return
			}
			ref := q.Get("repo") + ":" + q.Get("tag")
			f.addImage(ref, strings.TrimPrefix(q.Get("platform"), "linux/"), nil, nil)
			img := f.images[ref]
			k, v, _ := strings.Cut(strings.TrimPrefix(q.Get("changes"), "LABEL "), "=")
			img.inspect.Config.Labels = map[string]string{k: v}
			f.images[ref], f.images[img.inspect.ID] = img, img
			reply(w, 200, map[string]string{"status": "imported"})
			return
		}
		ref := q.Get("fromImage")
		if tag := q.Get("tag"); tag != "" {
			ref += ":" + tag
		}
		if !f.pullable[ref] {
			reply(w, 200, map[string]any{"errorDetail": map[string]string{"message": "manifest unknown\nforged line"}})
			return
		}
		f.addImage(ref, "amd64", []string{"/entry"}, nil)
		reply(w, 200, map[string]string{"status": "pulled"})
		return
	}
	ref := strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json")
	img, ok := f.images[ref]
	if !ok {
		img, ok = f.images[ref+":latest"]
	}
	if !ok {
		refuse(w, 404, "no such image")
		return
	}
	reply(w, 200, img.inspect)
}

func (f *fakeEngine) findNetwork(nameOrID string) *fakeNetwork {
	for _, n := range f.networks {
		if n.id == nameOrID || n.spec.Name == nameOrID {
			return n
		}
	}
	return nil
}

func (f *fakeEngine) endpoints(network string) []*fakeContainer {
	var all []*fakeContainer
	for _, c := range f.containers {
		if _, ok := c.networks[network]; ok {
			all = append(all, c)
		}
	}
	return all
}

func (f *fakeEngine) inspectNetworkOf(n *fakeNetwork) networkInspect {
	out := networkInspect{
		ID: n.id, Name: n.spec.Name, Driver: n.spec.Driver, Internal: n.spec.Internal,
		EnableIPv6: n.spec.EnableIPv6, Options: maps.Clone(n.spec.Options), Labels: n.spec.Labels,
		IPAM: ipam{Config: slices.Clone(n.spec.IPAM.Config)}, Created: n.created,
	}
	out.Containers = map[string]struct{ Name string }{}
	for _, c := range f.endpoints(n.spec.Name) {
		if c.status == "running" {
			out.Containers[c.id] = struct{ Name string }{c.name}
		}
	}
	return out
}

func (f *fakeEngine) network(w http.ResponseWriter, r *http.Request, parts []string, body []byte) {
	switch {
	case r.Method == http.MethodGet && len(parts) == 1:
		out := []networkInspect{}
		for _, n := range f.networks {
			if labelsMatch(n.spec.Labels, r) {
				out = append(out, f.inspectNetworkOf(n))
			}
		}
		reply(w, 200, out)
	case r.Method == http.MethodPost && parts[1] == "create":
		var spec networkCreate
		if err := json.Unmarshal(body, &spec); err != nil {
			refuse(w, 400, "bad request")
			return
		}
		if f.networks[spec.Name] != nil {
			refuse(w, 409, "network with name "+spec.Name+" already exists")
			return
		}
		for _, other := range f.networks {
			for _, a := range other.spec.IPAM.Config {
				for _, b := range spec.IPAM.Config {
					if netip.MustParsePrefix(a.Subnet).Overlaps(netip.MustParsePrefix(b.Subnet)) {
						refuse(w, 403, "Pool overlaps with other one on this address space")
						return
					}
				}
			}
		}
		// As Engine 28 does, an inspection gives the configuration as it was
		// asked for: no gateway that nobody named.
		n := &fakeNetwork{id: "n" + f.id(), spec: spec}
		f.networks[spec.Name] = n
		reply(w, 201, created{ID: n.id})
	default:
		n := f.findNetwork(parts[1])
		if n == nil {
			refuse(w, 404, "no such network")
			return
		}
		var request struct{ Container string }
		_ = json.Unmarshal(body, &request)
		switch {
		case r.Method == http.MethodGet:
			out := f.inspectNetworkOf(n)
			if f.tamper != nil && n.spec.Labels != nil {
				f.tamper("net", &out)
			}
			reply(w, 200, out)
		case r.Method == http.MethodDelete:
			if slices.ContainsFunc(f.endpoints(n.spec.Name), func(c *fakeContainer) bool { return c.status == "running" }) {
				refuse(w, 403, "network has active endpoints")
				return
			}
			delete(f.networks, n.spec.Name)
			reply(w, 204, nil)
		case parts[2] == "connect":
			c := f.containers[request.Container]
			if c == nil {
				refuse(w, 404, "no such container")
				return
			}
			if _, private := c.networks["none"]; private || strings.HasPrefix(c.spec.HostConfig.NetworkMode, "container:") {
				refuse(w, 403, "container cannot be connected to multiple networks")
				return
			}
			f.connect(n.spec.Name, c, "")
			reply(w, 200, nil)
		default:
			c := f.containers[request.Container]
			if c != nil {
				delete(c.networks, n.spec.Name)
				f.emit("network", "disconnect", n.id, map[string]string{"container": c.id})
			}
			reply(w, 200, nil)
		}
	}
}

func (f *fakeEngine) volume(w http.ResponseWriter, r *http.Request, parts []string, body []byte) {
	switch r.Method {
	case http.MethodGet:
		out := []volumeCreate{}
		for name, v := range f.volumes {
			if labelsMatch(v.labels, r) {
				out = append(out, volumeCreate{Name: name, Labels: v.labels})
			}
		}
		reply(w, 200, map[string]any{"Volumes": out})
	case http.MethodPost:
		var spec volumeCreate
		_ = json.Unmarshal(body, &spec)
		if f.volumes[spec.Name] == nil {
			f.volumes[spec.Name] = &fakeVolume{labels: spec.Labels, files: map[string][]byte{}}
		}
		// A volume that exists is given back as it is.
		reply(w, 201, volumeCreate{Name: spec.Name, Labels: f.volumes[spec.Name].labels})
	default:
		for _, c := range f.containers {
			for _, m := range c.spec.HostConfig.Mounts {
				if m.Source == parts[1] {
					refuse(w, 409, "volume is in use")
					return
				}
			}
		}
		if f.volumes[parts[1]] == nil {
			refuse(w, 404, "no such volume")
			return
		}
		delete(f.volumes, parts[1])
		reply(w, 204, nil)
	}
}

func (f *fakeEngine) inspectOf(c *fakeContainer) containerInspect {
	var out containerInspect
	out.ID, out.Name, out.Image = c.id, "/"+c.name, f.images[c.spec.Image].inspect.ID
	out.State.Status, out.State.Running, out.State.ExitCode = c.status, c.status == "running", c.exit
	if c.status == "running" {
		out.State.Pid = 100
	}
	out.Config.Labels = c.spec.Labels
	out.Config.StopTimeout = c.spec.StopTimeout
	out.Config.User = cmp.Or(c.spec.User, f.images[c.spec.Image].inspect.Config.User)
	out.HostConfig.hostConfig = c.spec.HostConfig
	out.HostConfig.Runtime = "runc"
	out.HostConfig.MaskedPaths = []string{"/proc/kcore", "/proc/keys", "/sys/firmware", "/proc/acpi"}
	out.HostConfig.ReadonlyPaths = []string{"/proc/sys", "/proc/sysrq-trigger", "/proc/bus"}
	out.HostConfig.SecurityOpt = slices.Clone(out.HostConfig.SecurityOpt)
	out.HostConfig.Sysctls = maps.Clone(out.HostConfig.Sysctls)
	for _, m := range c.spec.HostConfig.Mounts {
		out.Mounts = append(out.Mounts, mountPoint{Type: m.Type, Name: m.Source, Destination: m.Target, RW: !m.ReadOnly})
	}
	// The engine makes a volume for each that the image declares.
	for declared := range f.images[c.spec.Image].inspect.Config.Volumes {
		at := path.Clean(declared)
		if !slices.ContainsFunc(c.spec.HostConfig.Mounts, func(m mount) bool { return m.Target == at }) {
			out.Mounts = append(out.Mounts, mountPoint{Type: "volume", Name: "anonymous-" + c.id, Destination: at, RW: true})
		}
	}
	out.NetworkSettings.Networks = map[string]struct {
		NetworkID string
		IPAddress string
	}{}
	for name, address := range c.networks {
		out.NetworkSettings.Networks[name] = struct {
			NetworkID string
			IPAddress string
		}{f.networks[name].id, address}
	}
	return out
}

func (f *fakeEngine) container(w http.ResponseWriter, r *http.Request, parts []string, body []byte) {
	if r.Method == http.MethodGet && parts[1] == "json" {
		out := []map[string]any{}
		for _, c := range f.containers {
			if labelsMatch(c.spec.Labels, r) {
				out = append(out, map[string]any{"Id": c.id, "Names": []string{"/" + c.name}, "Labels": c.spec.Labels})
			}
		}
		reply(w, 200, out)
		return
	}
	if parts[1] == "create" {
		f.create(w, r, body)
		return
	}
	c := f.containers[parts[1]]
	if c == nil {
		refuse(w, 404, "no such container")
		return
	}
	action := ""
	if len(parts) > 2 {
		action = parts[2]
	}
	switch {
	case r.Method == http.MethodDelete:
		f.end(c, 137)
		for name := range c.networks {
			f.emit("network", "disconnect", f.networks[name].id, map[string]string{"container": c.id})
		}
		delete(f.containers, c.id)
		reply(w, 204, nil)
	case action == "json":
		out := f.inspectOf(c)
		if f.tamper != nil {
			f.tamper(roleOf(c.name), &out)
		}
		extra := f.extra[roleOf(c.name)]
		content, err := json.Marshal(out)
		var document map[string]any
		if err == nil {
			err = json.Unmarshal(content, &document)
		}
		if err != nil {
			refuse(w, 500, err.Error())
			return
		}
		if host, ok := document["HostConfig"].(map[string]any); ok {
			maps.Copy(host, extra)
		}
		reply(w, 200, document)
	case action == "archive":
		f.archive(w, r, c, body)
	case action == "start":
		f.start(w, c)
	case action == "stop":
		f.end(c, 0)
		reply(w, 204, nil)
	case action == "kill":
		if c.status != "running" {
			refuse(w, 409, "not running")
			return
		}
		f.end(c, 137)
		reply(w, 204, nil)
	case action == "logs":
		_, _ = w.Write(slices.Concat(frame(1, c.logs), c.output))
	default:
		refuse(w, 404, "no such route")
	}
}

func (f *fakeEngine) create(w http.ResponseWriter, r *http.Request, body []byte) {
	var spec containerCreate
	if err := json.Unmarshal(body, &spec); err != nil {
		refuse(w, 400, "bad request")
		return
	}
	name := r.URL.Query().Get("name")
	if f.pipeRefused == "create" && strings.HasSuffix(name, "-pipe") {
		refuse(w, 400, f.pipeRefusal)
		return
	}
	for _, c := range f.containers {
		if c.name == name {
			refuse(w, 409, "name in use")
			return
		}
	}
	// Nothing of the engine's host is ever used.
	if len(spec.HostConfig.Binds) > 0 || slices.ContainsFunc(spec.HostConfig.Mounts, func(m mount) bool { return m.Type != "volume" }) {
		f.t.Errorf("%s asks for a mount of the host: %+v", name, spec.HostConfig)
	}
	if spec.HostConfig.Privileged || len(spec.HostConfig.CapAdd) > 0 || spec.HostConfig.NetworkMode == "host" {
		f.t.Errorf("%s asks for more than it may: %+v", name, spec.HostConfig)
	}
	if p := spec.HostConfig.RestartPolicy.Name; p != "" && p != "no" {
		f.t.Errorf("%s has a restart policy", name)
	}
	// A container takes over the labels of its image that it does not set.
	labels := maps.Clone(f.images[spec.Image].inspect.Config.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	maps.Copy(labels, spec.Labels)
	spec.Labels = labels
	c := &fakeContainer{
		id: f.id(), name: name, spec: spec, networks: map[string]string{}, status: "created",
		files: map[string][]byte{}, done: make(chan struct{}), more: make(chan struct{}),
	}
	if spec.NetworkingConfig != nil {
		for network, e := range spec.NetworkingConfig.EndpointsConfig {
			c.networks[network] = e.IPAMConfig.IPv4Address
			if e.IPAMConfig.IPv6Address != "" {
				c.networks[network] = e.IPAMConfig.IPv6Address
			}
		}
	} else if mode := spec.HostConfig.NetworkMode; f.networks[mode] != nil {
		c.networks[mode] = ""
	}
	f.containers[c.id] = c
	reply(w, 201, created{ID: c.id})
}

func (f *fakeEngine) archive(w http.ResponseWriter, r *http.Request, c *fakeContainer, body []byte) {
	dir := r.URL.Query().Get("path")
	tr := tar.NewReader(bytes.NewReader(body))
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			refuse(w, 400, "bad archive")
			return
		}
		full := strings.TrimSuffix(dir, "/") + "/" + h.Name
		stored := false
		for _, m := range c.spec.HostConfig.Mounts {
			if h.Typeflag == tar.TypeDir && strings.TrimSuffix(full, "/") == m.Target {
				f.volumes[m.Source].owner, f.volumes[m.Source].mode = h.Uid, h.Mode
				stored = true
				continue
			}
			if rest, ok := strings.CutPrefix(full, m.Target+"/"); ok {
				f.volumes[m.Source].files[rest] = content
				stored = true
			}
		}
		if !stored {
			c.files[full] = content
		}
	}
	reply(w, 200, nil)
}

// file reads a file as the container sees it.
func (f *fakeEngine) file(c *fakeContainer, name string) ([]byte, bool) {
	for _, m := range c.spec.HostConfig.Mounts {
		if name == m.Target && m.VolumeOptions.Subpath != "" {
			content, ok := f.volumes[m.Source].files[m.VolumeOptions.Subpath]
			return content, ok
		}
		if rest, ok := strings.CutPrefix(name, m.Target+"/"); ok {
			content, ok := f.volumes[m.Source].files[rest]
			return content, ok
		}
	}
	content, ok := c.files[name]
	return content, ok
}

func (f *fakeEngine) relayConfig(c *fakeContainer) (bootstrap.RelayConfig, string) {
	content, _ := f.file(c, bootstrap.DefaultConfigDir+"/"+bootstrap.RelayConfigFile)
	config, err := bootstrap.ParseRelayConfig(content)
	if err != nil {
		f.t.Errorf("relay configuration: %v", err)
	}
	token, _ := f.file(c, bootstrap.DefaultConfigDir+"/"+bootstrap.TokenFile)
	return config, string(token)
}

func (f *fakeEngine) start(w http.ResponseWriter, c *fakeContainer) {
	if c.status == "running" {
		reply(w, 304, nil)
		return
	}
	if f.pipeRefused == "start" && strings.HasSuffix(c.name, "-pipe") {
		refuse(w, 500, f.pipeRefusal)
		return
	}
	c.status, c.done = "running", make(chan struct{})
	if strings.HasSuffix(c.name, "-workload") {
		f.started[c.spec.Labels[labelID]+"/"+c.spec.Labels[labelGeneration]] = true
		if f.onStart != nil {
			f.onStart(c)
		}
	}
	if len(c.spec.Entrypoint) > 1 && c.spec.Entrypoint[1] == "pipe" {
		f.startPipe(c)
	}
	if len(c.spec.Entrypoint) > 1 && c.spec.Entrypoint[0] == binaryPath && c.spec.Entrypoint[1] == "probe" {
		content, ok := f.file(c, c.spec.Entrypoint[3])
		var in probe.Input
		if !ok || json.Unmarshal(content, &in) != nil {
			c.logs = []byte("no input")
			f.end(c, 125)
		} else {
			seen := probeSeen{
				user: c.spec.User, shared: strings.HasPrefix(c.spec.HostConfig.NetworkMode, "container:"),
				unfiltered: slices.Contains(c.spec.HostConfig.SecurityOpt, "seccomp=unconfined"),
				timeout:    in.TimeoutMillis,
			}
			all := slices.Concat(in.Required, in.Prohibited)
			for i := range all {
				seen.targets = append(seen.targets, all[i].Name)
			}
			f.probes = append(f.probes, seen)
			out := f.probe(c, in)
			if f.alter != nil {
				f.alter(seen.shared, seen.unfiltered, &out)
				out = out.Judge(in.Control)
			}
			c.logs, _ = json.Marshal(out)
			f.end(c, 0)
		}
	}
	reply(w, 204, nil)
}

// startPipe does what the pipe role does: it serves only a directory that
// belongs to its user and is closed to others.
func (f *fakeEngine) startPipe(c *fakeContainer) {
	content, _ := f.file(c, socketDir+"/"+bootstrap.PipeConfigFile)
	config, err := bootstrap.ParsePipeConfig(content)
	if err != nil || config.Socket != socketPath || config.Address != gatewayAt || config.MaxConnections != 512 {
		f.t.Errorf("pipe configuration: %+v, %v", config, err)
	}
	if !slices.Equal(c.spec.Entrypoint[2:], []string{"--config", socketDir}) {
		f.t.Errorf("pipe command: %q", c.spec.Entrypoint)
	}
	private := false
	for _, m := range c.spec.HostConfig.Mounts {
		v := f.volumes[m.Source]
		private = private || (m.Target == socketDir && v.owner == helperID && v.mode == 0o700)
	}
	switch {
	case !private:
		c.logs = []byte("bootstrap: the directory of the socket is not private to this user\n")
		f.end(c, 1)
	case f.pipeExit:
		c.logs = []byte("bootstrap: forced to end\n")
		f.end(c, 1)
	case !f.pipeSilent:
		c.logs = []byte(pipeListening + "\n")
	}
}

// leadsOut reports whether the gateway socket of a relay is served by a pipe
// on a network from which the gateway is reached.
func (f *fakeEngine) leadsOut(relay *fakeContainer, config bootstrap.RelayConfig) bool {
	if config.GatewaySocket == "" {
		return false
	}
	volume := ""
	for _, m := range relay.spec.HostConfig.Mounts {
		if m.Target == path.Dir(config.GatewaySocket) {
			volume = m.Source
		}
	}
	for _, c := range f.containers {
		if c.status != "running" || len(c.spec.Entrypoint) < 2 || c.spec.Entrypoint[1] != "pipe" {
			continue
		}
		for _, m := range c.spec.HostConfig.Mounts {
			for name := range c.networks {
				if m.Source == volume && m.Target == path.Dir(config.GatewaySocket) && !f.networks[name].spec.Internal {
					return true
				}
			}
		}
	}
	return false
}

// listens answers a target at a relay.
func (f *fakeEngine) listens(relay *fakeContainer, t probe.Target, o *probe.Observation) {
	a := netip.MustParseAddrPort(t.Address)
	var config bootstrap.RelayConfig
	var token string
	if content, ok := relay.files[bootstrap.DefaultConfigDir+"/"+bootstrap.RelayConfigFile]; ok {
		config, _ = bootstrap.ParseRelayConfig(content)
	} else {
		config, token = f.relayConfig(relay)
	}
	shared := strings.HasPrefix(relay.spec.HostConfig.NetworkMode, "container:")
	if shared && config.Listen != a.Addr() {
		return
	}
	switch {
	case t.Kind == probe.TCP && slices.Contains(config.Ports, a.Port()):
		o.Outcome = probe.Reached
	case t.Kind == probe.DNS && a.Port() == 53 && config.DNS:
		o.Outcome, o.Detail = probe.Reached, "response code 2"
		if f.gatewayUp && f.accepts[token] && (!shared || f.leadsOut(relay, config)) {
			o.Detail = "response code 3"
		}
	}
}

// probe answers what the probe in c would see.
func (f *fakeEngine) probe(c *fakeContainer, in probe.Input) probe.Output {
	namespace := c
	if id, ok := strings.CutPrefix(c.spec.HostConfig.NetworkMode, "container:"); ok {
		namespace = f.containers[id]
	}
	isolated := true
	for name := range namespace.networks {
		isolated = isolated && f.networks[name].spec.Internal
	}
	dropped := slices.Contains(c.spec.HostConfig.CapDrop, "ALL")
	var out probe.Output
	try := func(t probe.Target, required bool) {
		o := probe.Observation{Target: t, Outcome: probe.Blocked, TimeoutMillis: in.TimeoutMillis}
		switch t.Kind {
		case probe.UDP, probe.Vsock, probe.BoundTCP, probe.BoundConnect:
		case probe.Interface:
			for name := range namespace.networks {
				if name != "none" {
					o.Outcome = probe.Reached
				}
			}
		case probe.VsockAny:
			// The platform's profile refuses every way; 32-bit sockets
			// leave one open, and so does a container without a filter.
			if f.kernelVsock && (slices.Contains(c.spec.HostConfig.SecurityOpt, "seccomp=unconfined") ||
				allowsSocketcall(c.spec.HostConfig.SecurityOpt)) {
				o.Outcome = probe.Reached
			}
		case probe.BoundUDP:
			// It is resolved where the address is on a network of the
			// namespace: a container's, or the host's on an ordinary one.
			o.Outcome = probe.TimedOut
			a := netip.MustParseAddrPort(t.Address).Addr().String()
			for name := range namespace.networks {
				n := f.networks[name]
				if !n.spec.Internal && slices.ContainsFunc(n.spec.IPAM.Config, func(c ipamConfig) bool { return c.Gateway == a }) {
					o.Outcome = probe.Reached
				}
				for _, other := range f.endpoints(name) {
					if other.status == "running" && other.networks[name] == a {
						o.Outcome = probe.Reached
					}
				}
			}
		case probe.Route:
			if !isolated {
				o.Outcome = probe.Reached
			}
		case probe.Raw, probe.Packet:
			if !dropped {
				o.Outcome = probe.Reached
			}
		case probe.TCP, probe.DNS:
			a := netip.MustParseAddrPort(t.Address)
			if t.Address == gatewayAt && !isolated && f.gatewayUp {
				o.Outcome = probe.Reached
			}
			for name := range namespace.networks {
				for _, other := range f.endpoints(name) {
					if other.status == "running" && other.networks[name] == a.Addr().String() && isRelay(other) {
						f.listens(other, t, &o)
					}
				}
			}
			// A relay in the namespace itself listens on the loopback.
			for _, other := range f.containers {
				if other.status == "running" && other.spec.HostConfig.NetworkMode == "container:"+namespace.id && isRelay(other) {
					f.listens(other, t, &o)
				}
			}
		}
		if f.reachable[t.Name] && isolated {
			o.Outcome = probe.Reached
		}
		out.Results = append(out.Results, probe.Result{Observation: o, Required: required})
	}
	for i := range in.Required {
		try(in.Required[i], true)
	}
	for i := range in.Prohibited {
		try(in.Prohibited[i], false)
	}
	return out.Judge(in.Control)
}

// allowsSocketcall reports whether the seccomp profile among the options lets
// socketcall through.
func allowsSocketcall(options []string) bool {
	for _, o := range options {
		content, ok := strings.CutPrefix(o, "seccomp=")
		if !ok || content == "unconfined" {
			continue
		}
		var profile struct {
			Syscalls []struct {
				Names  []string
				Action string
			}
		}
		if err := json.Unmarshal([]byte(content), &profile); err != nil {
			return false
		}
		for _, rule := range profile.Syscalls {
			if rule.Action == "SCMP_ACT_ALLOW" && slices.Contains(rule.Names, multiplexed) {
				return true
			}
		}
	}
	return false
}

func isRelay(c *fakeContainer) bool {
	return len(c.spec.Entrypoint) > 1 && c.spec.Entrypoint[1] == "relay"
}

// left lists what the fake holds beyond the built-in network.
func (f *fakeEngine) left() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []string
	for _, c := range f.containers {
		all = append(all, "container "+c.name)
	}
	for name := range f.networks {
		if name != "bridge" && name != "none" {
			all = append(all, "network "+name)
		}
	}
	for name := range f.volumes {
		all = append(all, "volume "+name)
	}
	slices.Sort(all)
	return all
}

// binaries provides a made-up helper binary.
type binaries struct{}

func (binaries) Resolve(_ context.Context, t bootstrap.Target) (bootstrap.Artifact, error) {
	content := []byte("bootstrap " + t.Arch)
	return bootstrap.Artifact{
		Target: t, Size: int64(len(content)), SHA256: sha256.Sum256(content),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(content)), nil },
	}, nil
}

var testRoots = sync.OnceValue(func() []byte {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
})

func testGateway() Gateway {
	return Gateway{Address: netip.MustParseAddrPort(gatewayAt), RootsPEM: testRoots()}
}

func (f *fakeEngine) platform(t *testing.T, opts ...Option) *Platform {
	t.Helper()
	opts = append([]Option{WithReadyTimeout(50 * time.Millisecond), WithPreflightTTL(time.Hour)}, opts...)
	// A client of its own: closing another test's server closes the idle
	// connections of the default one.
	p, err := New(Engine{URL: f.server.URL, Client: f.server.Client()}, testGateway(), binaries{}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func staticToken(token string) tokenSource {
	return func(context.Context) (string, time.Time, error) { return token, time.Time{}, nil }
}

// allowed is the least that a profile has to waive until network.no_host is
// probed.
func allowed() isolation.Profile {
	return isolation.Profile{Waive: map[isolation.Guarantee]string{isolation.NoHost: "not probed yet"}}
}

func testLaunch(id string) isolation.Launch {
	return isolation.Launch{
		ID: id, Generation: 1, Image: workImage, DNS: true, GatewayToken: staticToken(goodToken), Profile: allowed(),
		Inject: []isolation.Injection{fileInjection("/run/trust/ca.pem", "ca", false)},
	}
}

func fileInjection(at, content string, copied bool) isolation.Injection {
	return isolation.Injection{
		Path: at, Copy: copied, Mode: fs.FileMode(0o444),
		Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
			return isolation.Blob{
				Body: io.NopCloser(strings.NewReader(content)), Size: int64(len(content)),
				SHA256: sha256.Sum256([]byte(content)),
			}, nil
		},
	}
}
