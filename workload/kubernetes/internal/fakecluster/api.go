// Package fakecluster is a Kubernetes API server with Calico, a kubelet and a
// network, as far as the tests of the module need them. It runs the real start
// gate against a model of the policies that are stored in it.
package fakecluster

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Object is a stored object.
type Object = map[string]any

// Cluster is the fake. The exported fields are set before use or with Do.
type Cluster struct {
	// Deny answers a request with an error status; 0 lets it through.
	Deny func(method, path string) (status int, reason string)
	// Mutate changes an object as it is created, like admission.
	Mutate func(path string, o Object)
	// Offline drops every connection.
	Offline bool
	// NoGC keeps what belongs to a deleted object, for the test to remove.
	NoGC bool
	// KeepPods leaves deleted Pods in place, marked as being deleted.
	KeepPods bool
	// Stubborn makes the programs of Pods ignore SIGTERM: a Pod that is deleted
	// lasts as long as its grace period.
	Stubborn bool
	// TopologyLabels copies the zone and region of the node to a Pod when it is
	// scheduled, as the admission plugin of Kubernetes 1.35 does.
	TopologyLabels bool
	// GateSaid is called when a start gate says something, before it can be
	// read.
	GateSaid func(c *Cluster)
	// Interfaces are network interfaces that Pods have besides eth0.
	Interfaces []string
	// AdminVersions are the versions of policy.networking.k8s.io that are
	// installed; none is installed by default.
	AdminVersions []string
	// MissWrites numbers the changes of a gate's annotation that its file does
	// not show, as with a kubelet that misses an update: the file changes with
	// the next one that is not missed.
	MissWrites []int
	// AdminResources are resources that each of those versions serves besides
	// the known ones.
	AdminResources []string
	// HostOpen makes the node of a Pod reachable although policies select it.
	HostOpen bool
	// Deaf lists addresses, as "ip:port", at which nothing ever answers.
	Deaf map[string]bool
	// Open lists addresses that answer whoever the network lets through.
	Open map[string]bool
	// Now is the time of the API server, for creation timestamps; nil is the
	// system clock.
	Now func() time.Time
	// Unenforced leaves the policies stored and without effect, as before a
	// node has put them in place.
	Unenforced bool
	// Vsock lets Pods open vsock sockets.
	Vsock bool
	// NodeCanaries are the addresses on which the operator's canary answers.
	NodeCanaries map[string]bool
	// Canaries are the canary Pods that were run, as they were created.
	Canaries []Object
	// CanaryStops ends the canaries on the nodes when a workload first tries
	// them.
	CanaryStops bool
	// Listening are the ports of the gateway Pods.
	Listening map[int]bool

	mu       sync.Mutex
	objects  map[string]Object
	version  int
	serial   int
	free     []string // addresses of removed Pods, for the next ones
	watches  map[chan struct{}]string
	pods     map[string]*kubelet // by UID
	started  map[string]int      // Pods whose workload ran, by instance and generation
	server   *httptest.Server
	closed   bool
	running  sync.WaitGroup
	stopping chan struct{}
}

// New starts a cluster with two nodes, the namespaces gw, work, ctl and host,
// one gateway Pod, and Calico as installed by its manifest plus the setting
// that drops traffic to the node.
func New() *Cluster {
	c := &Cluster{
		objects: map[string]Object{}, watches: map[chan struct{}]string{}, pods: map[string]*kubelet{},
		started: map[string]int{}, stopping: make(chan struct{}), Listening: map[int]bool{9999: true}, Deaf: map[string]bool{}, Open: map[string]bool{}, NodeCanaries: map[string]bool{},
	}
	c.server = httptest.NewServer(c)
	for _, ns := range []string{"default", "kube-system", "gw", "work", "ctl", "host"} {
		labels := map[string]any{"kubernetes.io/metadata.name": ns}
		if ns == "work" || ns == "ctl" {
			labels["pod-security.kubernetes.io/enforce"] = "restricted"
		}
		c.Put("/api/v1/namespaces/"+ns, Object{"metadata": Object{"name": ns, "labels": labels}})
	}
	for i, n := range []string{"n1", "n2"} {
		c.Put("/api/v1/nodes/"+n, Object{
			"metadata": Object{
				"name": n, "labels": Object{"kubernetes.io/os": "linux", "kubernetes.io/arch": "amd64"},
				"annotations": Object{"projectcalico.org/IPv4IPIPTunnelAddr": fmt.Sprintf("192.168.%d.1", i+1)},
			},
			"status": Object{"conditions": []any{Object{"type": "Ready", "status": "True"}}},
		})
	}
	service := func(ns, name string, ips ...any) {
		c.Put("/api/v1/namespaces/"+ns+"/services/"+name, Object{
			"metadata": Object{"name": name}, "spec": Object{"clusterIP": ips[0], "clusterIPs": ips},
		})
	}
	service("default", "kubernetes", "10.96.0.1")
	service("kube-system", "kube-dns", "10.96.0.10")
	c.Put("/api/v1/namespaces/gw/pods/gateway", Object{
		"metadata": Object{"name": "gateway", "labels": Object{"app": "gateway"}},
		"spec":     Object{},
		"status": Object{"phase": "Running", "podIPs": []any{
			Object{"ip": "10.244.9.9"}, Object{"ip": "fd00:10:244::99"},
		}},
	})
	c.Put("/apis/apps/v1/namespaces/kube-system/daemonsets/calico-node", DaemonSet(
		"FELIX_DEFAULTENDPOINTTOHOSTACTION", "DROP", "FELIX_IPV6SUPPORT", "true"))
	c.Put("/apis/crd.projectcalico.org/v1/clusterinformations/default", Object{
		"metadata": Object{"name": "default"}, "spec": Object{"calicoVersion": "v3.33.1"},
	})
	return c
}

// DaemonSet is the DaemonSet of Felix with the environment of name and value
// pairs.
func DaemonSet(env ...string) Object {
	var list []any
	for i := 0; i+1 < len(env); i += 2 {
		list = append(list, Object{"name": env[i], "value": env[i+1]})
	}
	return Object{
		"metadata": Object{"name": "calico-node"},
		"spec": Object{"template": Object{"spec": Object{"containers": []any{
			Object{"name": "calico-node", "env": list},
		}}}},
	}
}

// URL is the address of the API server.
func (c *Cluster) URL() string { return c.server.URL }

// Close stops the Pods and the server.
func (c *Cluster) Close() {
	c.mu.Lock()
	if !c.closed {
		close(c.stopping)
	}
	c.closed = true
	for _, k := range c.pods {
		k.stop()
	}
	c.mu.Unlock()
	c.running.Wait()
	c.server.CloseClientConnections()
	c.server.Close()
}

// Do changes the settings of the cluster while it is in use.
func (c *Cluster) Do(change func(c *Cluster)) {
	c.mu.Lock()
	change(c)
	offline := c.Offline
	c.mu.Unlock()
	if offline {
		c.server.CloseClientConnections()
	}
}

// normal turns any value into what JSON would give.
func normal(v any) Object {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var o Object
	if err := json.Unmarshal(data, &o); err != nil {
		panic(err)
	}
	return o
}

// Map returns the object under key, making it if needed.
func Map(o Object, key string) Object {
	m, ok := o[key].(Object)
	if !ok {
		m = Object{}
		o[key] = m
	}
	return m
}

// Text is the string at a path of keys.
func Text(o Object, keys ...string) string {
	for _, k := range keys[:len(keys)-1] {
		next, ok := o[k].(Object)
		if !ok {
			return ""
		}
		o = next
	}
	s, _ := o[keys[len(keys)-1]].(string)
	return s
}

// Labels are the string values of a map of an object.
func Labels(o Object, keys ...string) map[string]string {
	for _, k := range keys {
		next, ok := o[k].(Object)
		if !ok {
			return nil
		}
		o = next
	}
	out := map[string]string{}
	for k, v := range o {
		out[k], _ = v.(string)
	}
	return out
}

// Put stores an object, as another party would.
func (c *Cluster) Put(path string, o Object) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store(path, normal(o))
}

// Get returns a copy of an object, or nil.
func (c *Cluster) Get(path string) Object {
	c.mu.Lock()
	defer c.mu.Unlock()
	if o := c.objects[path]; o != nil {
		return normal(o)
	}
	return nil
}

// Change alters a stored object.
func (c *Cluster) Change(path string, change func(Object)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := c.objects[path]
	if o == nil {
		return false
	}
	change(o)
	c.touch(path, o)
	return true
}

// Remove deletes an object and stops what runs for it.
func (c *Cluster) Remove(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remove(path)
}

// Paths lists the stored objects whose path contains part.
func (c *Cluster) Paths(part string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for path := range c.objects {
		if strings.Contains(path, part) {
			out = append(out, path)
		}
	}
	slices.Sort(out)
	return out
}

func (c *Cluster) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Cluster) store(path string, o Object) {
	m := Map(o, "metadata")
	if m["uid"] == nil {
		c.serial++
		m["uid"] = "uid-" + strconv.Itoa(c.serial)
	}
	c.objects[path] = o
	c.touch(path, o)
}

func (c *Cluster) touch(path string, o Object) {
	c.version++
	Map(o, "metadata")["resourceVersion"] = strconv.Itoa(c.version)
	c.notify(path)
}

func (c *Cluster) notify(path string) {
	collection := path[:strings.LastIndexByte(path, '/')]
	for ch, watched := range c.watches {
		if of := acrossNamespaces(path, watched); watched == collection || of[:strings.LastIndexByte(of, '/')] == watched {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}

func (c *Cluster) remove(path string) {
	o := c.objects[path]
	if o == nil {
		return
	}
	delete(c.objects, path)
	c.version++
	c.notify(path)
	uid := Text(o, "metadata", "uid")
	if k := c.pods[uid]; k != nil {
		k.stop()
		delete(c.pods, uid)
		c.free = append(c.free, k.addresses...)
	}
	if c.NoGC {
		return
	}
	for _, other := range slices.Collect(maps.Keys(c.objects)) {
		if owned := c.objects[other]; owned != nil && ownedBy(owned, uid) {
			c.remove(other)
		}
	}
}

func ownedBy(o Object, uid string) bool {
	m, _ := o["metadata"].(Object)
	refs, _ := m["ownerReferences"].([]any)
	for _, r := range refs {
		if ref, ok := r.(Object); ok && ref["uid"] == uid {
			return true
		}
	}
	return false
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, reason string) {
	reply(w, status, Object{"kind": "Status", "reason": reason, "message": reason})
}

const adminGroup = "/apis/policy.networking.k8s.io"

// served reports whether the path belongs to an API that is installed.
func (c *Cluster) served(path string) bool {
	if rest, ok := strings.CutPrefix(path, adminGroup); ok {
		c.mu.Lock()
		defer c.mu.Unlock()
		version, _, _ := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
		return len(c.AdminVersions) > 0 && (version == "" || slices.Contains(c.AdminVersions, version))
	}
	return !strings.HasPrefix(path, "/apis/projectcalico.org/")
}

// discover answers the discovery of the installed group of admin policies.
func (c *Cluster) discover(w http.ResponseWriter, path string) bool {
	if path != adminGroup && !strings.HasPrefix(path, adminGroup+"/") {
		return false
	}
	rest := strings.Trim(strings.TrimPrefix(path, adminGroup), "/")
	if strings.Contains(rest, "/") {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if rest == "" {
		var versions []any
		for _, v := range c.AdminVersions {
			versions = append(versions, Object{"version": v})
		}
		reply(w, http.StatusOK, Object{"name": "policy.networking.k8s.io", "versions": versions})
		return true
	}
	names := []string{"clusternetworkpolicies"}
	if rest == "v1alpha1" {
		names = []string{"adminnetworkpolicies", "baselineadminnetworkpolicies"}
	}
	var resources []any
	for _, n := range append(names, c.AdminResources...) {
		resources = append(resources, Object{"name": n}, Object{"name": n + "/status"})
	}
	reply(w, http.StatusOK, Object{"resources": resources})
	return true
}

// isCollection reports whether a path names a collection.
func isCollection(path string) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	skip := 2 // api, v1
	if parts[0] == "apis" {
		skip = 3
	}
	rest := parts[min(skip, len(parts)):]
	if len(rest) >= 3 && rest[0] == "namespaces" {
		rest = rest[2:]
	}
	return len(rest) == 1
}

func selected(o Object, q map[string][]string) bool {
	if s := q["labelSelector"]; len(s) > 0 && s[0] != "" {
		labels := Labels(o, "metadata", "labels")
		for pair := range strings.SplitSeq(s[0], ",") {
			k, v, _ := strings.Cut(pair, "=")
			if have, ok := labels[k]; !ok || have != v {
				return false
			}
		}
	}
	return true
}

// acrossNamespaces returns path as a member of the collection that lists one
// resource of a group in every namespace, if that is what is asked for, and
// path itself otherwise.
func acrossNamespaces(path, collection string) string {
	parts, want := strings.Split(path, "/"), strings.Split(collection, "/")
	// "", apis, group, version, [namespaces, ns,] resource, name
	if len(want) == 5 && want[1] == "apis" && len(parts) == 8 && parts[4] == "namespaces" {
		return strings.Join(append(parts[:4:4], parts[6:]...), "/")
	}
	return path
}

// ServeHTTP is the API server.
func (c *Cluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	body, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	offline, deny := c.Offline, c.Deny
	c.mu.Unlock()
	if offline {
		panic(http.ErrAbortHandler)
	}
	if deny != nil {
		method := r.Method
		if r.URL.Query().Get("watch") == "true" {
			method = "WATCH"
		} else if method == http.MethodGet && isCollection(path) {
			method = "LIST"
		}
		if status, reason := deny(method, path); status != 0 {
			fail(w, status, reason)
			return
		}
	}
	switch {
	case path == "/version":
		reply(w, http.StatusOK, Object{"gitVersion": "v1.36.4"})
	case !c.served(path):
		fail(w, http.StatusNotFound, "NotFound")
	case r.Method == http.MethodGet && c.discover(w, path):
	case r.URL.Query().Get("watch") == "true":
		c.watch(w, r)
	case strings.HasSuffix(path, "/log"):
		c.log(w, r, strings.TrimSuffix(path, "/log"))
	case r.Method == http.MethodGet && isCollection(path):
		c.list(w, r)
	default:
		c.object(w, r, body) //nolint:contextcheck // Pods outlive the request
	}
}

func (c *Cluster) list(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	items := []any{}
	prefix := r.URL.Path + "/"
	metadataOnly := strings.Contains(r.Header.Get("Accept"), "as=PartialObjectMetadataList")
	from, _ := strconv.Atoi(r.URL.Query().Get("continue"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	next, matched := "", 0
	for _, path := range slices.Sorted(maps.Keys(c.objects)) {
		name, ok := strings.CutPrefix(acrossNamespaces(path, r.URL.Path), prefix)
		if !ok || strings.Contains(name, "/") || !selected(c.objects[path], r.URL.Query()) {
			continue
		}
		matched++
		switch {
		case matched <= from:
		case limit > 0 && len(items) == limit:
			next = strconv.Itoa(from + limit)
		case metadataOnly:
			items = append(items, Object{"metadata": c.objects[path]["metadata"]})
		default:
			items = append(items, c.objects[path])
		}
	}
	reply(w, http.StatusOK, Object{
		"metadata": Object{"resourceVersion": strconv.Itoa(c.version), "continue": next}, "items": items,
	})
}

func (c *Cluster) watch(w http.ResponseWriter, r *http.Request) {
	ch := make(chan struct{}, 1)
	c.mu.Lock()
	c.watches[ch] = r.URL.Path
	// Whatever happened since the version that was asked for is reported.
	if r.URL.Query().Get("resourceVersion") != strconv.Itoa(c.version) {
		ch <- struct{}{}
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.watches, ch)
	}()
	flusher, _ := w.(http.Flusher)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			c.mu.Lock()
			version := strconv.Itoa(c.version)
			c.mu.Unlock()
			_ = json.NewEncoder(w).Encode(Object{"type": "MODIFIED", "object": Object{"metadata": Object{"resourceVersion": version}}})
			flusher.Flush()
		}
	}
}

func (c *Cluster) log(w http.ResponseWriter, r *http.Request, path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := c.objects[path]
	if o == nil {
		fail(w, http.StatusNotFound, "NotFound")
		return
	}
	k := c.pods[Text(o, "metadata", "uid")]
	if k == nil {
		fail(w, http.StatusBadRequest, "BadRequest")
		return
	}
	data := k.logs[r.URL.Query().Get("container")]
	if r.URL.Query().Get("tailLines") == "1" {
		lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
		data = lines[len(lines)-1]
	}
	if limit, err := strconv.Atoi(r.URL.Query().Get("limitBytes")); err == nil && limit < len(data) {
		data = data[:limit]
	}
	_, _ = w.Write(data)
}

func merge(into, patch Object) {
	for k, v := range patch {
		if m, ok := v.(Object); ok {
			merge(Map(into, k), m)
			continue
		}
		if v == nil {
			delete(into, k)
			continue
		}
		into[k] = v
	}
}

func (c *Cluster) object(w http.ResponseWriter, r *http.Request, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	path := r.URL.Path
	var in Object
	if len(body) > 0 {
		if err := json.Unmarshal(body, &in); err != nil {
			fail(w, http.StatusBadRequest, "BadRequest")
			return
		}
	}
	o := c.objects[path]
	switch r.Method {
	case http.MethodPost:
		path += "/" + Text(in, "metadata", "name")
		if c.objects[path] != nil {
			fail(w, http.StatusConflict, "AlreadyExists")
			return
		}
		delete(Map(in, "metadata"), "uid")
		Map(in, "metadata")["creationTimestamp"] = c.now().UTC().Format(time.RFC3339)
		if c.Mutate != nil {
			c.Mutate(path, in)
		}
		if strings.Contains(path, "/services/") {
			c.serial++
			spec := Map(in, "spec")
			ips := []any{fmt.Sprintf("10.96.1.%d", c.serial%250+1), fmt.Sprintf("fd00:10:96::%x", c.serial)}
			spec["clusterIP"], spec["clusterIPs"] = ips[0], ips
		}
		c.store(path, in)
		reply(w, http.StatusCreated, in)
		if strings.Contains(path, "/pods/") && !c.closed {
			c.run(path, in)
		}
	case http.MethodGet:
		if o == nil {
			fail(w, http.StatusNotFound, "NotFound")
			return
		}
		reply(w, http.StatusOK, o)
	case http.MethodPatch:
		if o == nil {
			fail(w, http.StatusNotFound, "NotFound")
			return
		}
		if uid := Text(in, "metadata", "uid"); uid != "" && uid != Text(o, "metadata", "uid") {
			fail(w, http.StatusConflict, "Conflict")
			return
		}
		merge(o, in)
		c.touch(path, o)
		reply(w, http.StatusOK, o)
	case http.MethodDelete:
		if o == nil {
			fail(w, http.StatusNotFound, "NotFound")
			return
		}
		pre, _ := in["preconditions"].(Object)
		if uid, _ := pre["uid"].(string); uid != "" && uid != Text(o, "metadata", "uid") {
			fail(w, http.StatusConflict, "Conflict")
			return
		}
		grace, _ := in["gracePeriodSeconds"].(float64)
		ended := Text(o, "status", "phase") == "Failed" || Text(o, "status", "phase") == "Succeeded"
		switch {
		case strings.Contains(path, "/pods/") && ended:
			// As the API server does: a Pod that has ended goes at once,
			// without a kubelet.
			c.remove(path)
		case strings.Contains(path, "/pods/") && c.KeepPods:
			Map(o, "metadata")["deletionTimestamp"] = "2000-01-01T00:00:00Z"
			c.touch(path, o)
		case strings.Contains(path, "/pods/") && grace > 0:
			Map(o, "metadata")["deletionTimestamp"] = "2000-01-01T00:00:00Z"
			c.touch(path, o)
			after := tick
			if c.Stubborn {
				after = time.Duration(grace) * time.Second
			}
			c.later(path, Text(o, "metadata", "uid"), after)
		default:
			c.remove(path)
		}
		reply(w, http.StatusOK, o)
	default:
		fail(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}
