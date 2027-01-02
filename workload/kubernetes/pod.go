package kubernetes

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
)

type pod struct {
	object
	Spec   podSpec   `json:"spec"`
	Status podStatus `json:"status,omitzero"`
}

type podSpec struct {
	AutomountServiceAccountToken  *bool               `json:"automountServiceAccountToken,omitempty"`
	EnableServiceLinks            *bool               `json:"enableServiceLinks,omitempty"`
	DNSPolicy                     string              `json:"dnsPolicy,omitempty"`
	DNSConfig                     *dnsConfig          `json:"dnsConfig,omitempty"`
	RestartPolicy                 string              `json:"restartPolicy,omitempty"`
	HostNetwork                   bool                `json:"hostNetwork,omitempty"`
	TerminationGracePeriodSeconds *int64              `json:"terminationGracePeriodSeconds,omitempty"`
	SecurityContext               *podSecurityContext `json:"securityContext,omitempty"`
	NodeName                      string              `json:"nodeName,omitempty"`
	ActiveDeadlineSeconds         *int64              `json:"activeDeadlineSeconds,omitempty"`
	NodeSelector                  map[string]string   `json:"nodeSelector,omitempty"`
	Affinity                      any                 `json:"affinity,omitempty"`
	RuntimeClassName              string              `json:"runtimeClassName,omitempty"`
	// Set by the server; the platform asks for none.
	ServiceAccountName string      `json:"serviceAccountName,omitempty"`
	InitContainers     []container `json:"initContainers,omitempty"`
	Containers         []container `json:"containers"`
	Volumes            []volume    `json:"volumes,omitempty"`
}

type dnsConfig struct {
	Nameservers []string `json:"nameservers"`
}

type seccompProfile struct {
	Type             string `json:"type"`
	LocalhostProfile string `json:"localhostProfile,omitempty"`
}

type podSecurityContext struct {
	RunAsNonRoot   *bool           `json:"runAsNonRoot,omitempty"`
	SeccompProfile *seccompProfile `json:"seccompProfile,omitempty"`
}

type securityContext struct {
	AllowPrivilegeEscalation *bool         `json:"allowPrivilegeEscalation,omitempty"`
	Capabilities             *capabilities `json:"capabilities,omitempty"`
	ReadOnlyRootFilesystem   *bool         `json:"readOnlyRootFilesystem,omitempty"`
	RunAsUser                *int64        `json:"runAsUser,omitempty"`
	RunAsGroup               *int64        `json:"runAsGroup,omitempty"`
	// The following are only set for the privileged control Pod, and refused
	// in a workload's Pod.
	RunAsNonRoot   *bool           `json:"runAsNonRoot,omitempty"`
	SeccompProfile *seccompProfile `json:"seccompProfile,omitempty"`
	Privileged     *bool           `json:"privileged,omitempty"`
}

type capabilities struct {
	Drop []string `json:"drop,omitempty"`
	Add  []string `json:"add,omitempty"`
}

type container struct {
	Name            string           `json:"name"`
	Image           string           `json:"image"`
	Command         []string         `json:"command,omitempty"`
	Args            []string         `json:"args,omitempty"`
	Env             []envVar         `json:"env,omitempty"`
	WorkingDir      string           `json:"workingDir,omitempty"`
	SecurityContext *securityContext `json:"securityContext,omitempty"`
	VolumeMounts    []volumeMount    `json:"volumeMounts,omitempty"`
	Resources       *resources       `json:"resources,omitempty"`
}

type resources struct {
	Limits map[string]string `json:"limits,omitempty"`
}

type envVar struct {
	Name      string     `json:"name"`
	Value     string     `json:"value,omitempty"`
	ValueFrom *valueFrom `json:"valueFrom,omitempty"`
}

type valueFrom struct {
	FieldRef *fieldRef `json:"fieldRef,omitempty"`
}

type fieldRef struct {
	APIVersion string `json:"apiVersion,omitempty"`
	FieldPath  string `json:"fieldPath"`
}

type volumeMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mountPath"`
	SubPath   string `json:"subPath,omitempty"`
	ReadOnly  bool   `json:"readOnly,omitempty"`
}

type volume struct {
	Name        string       `json:"name"`
	EmptyDir    *struct{}    `json:"emptyDir,omitempty"`
	Projected   *projected   `json:"projected,omitempty"`
	DownwardAPI *downwardAPI `json:"downwardAPI,omitempty"`
}

type projected struct {
	Sources []projection `json:"sources"`
}

type projection struct {
	ConfigMap *struct {
		Name string `json:"name"`
	} `json:"configMap,omitempty"`
}

type downwardAPI struct {
	Items []downwardItem `json:"items"`
}

type downwardItem struct {
	Path     string   `json:"path"`
	FieldRef fieldRef `json:"fieldRef"`
}

type podStatus struct {
	Phase                 string            `json:"phase,omitempty"`
	Reason                string            `json:"reason,omitempty"`
	Conditions            []podCondition    `json:"conditions,omitempty"`
	PodIPs                []podIP           `json:"podIPs,omitempty"`
	HostIPs               []podIP           `json:"hostIPs,omitempty"`
	HostIP                string            `json:"hostIP,omitempty"`
	InitContainerStatuses []containerStatus `json:"initContainerStatuses,omitempty"`
	ContainerStatuses     []containerStatus `json:"containerStatuses,omitempty"`
}

type podCondition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// evictedByKubelet reports the condition of a Pod that its kubelet ended: for
// an eviction, a preemption or the shutdown of its node. No other part of
// Kubernetes uses this reason. The kubelet sends it together with the phase, once
// no container of the Pod can still run.
func (s *podStatus) evictedByKubelet() bool {
	return slices.ContainsFunc(s.Conditions, func(c podCondition) bool {
		return c.Type == "DisruptionTarget" && c.Status == "True" && c.Reason == "TerminationByKubelet"
	})
}

type podIP struct {
	IP string `json:"ip"`
}

type containerStatus struct {
	Name  string `json:"name"`
	State struct {
		Waiting *struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"waiting,omitempty"`
		Running    *struct{} `json:"running,omitempty"`
		Terminated *struct {
			ExitCode int    `json:"exitCode"`
			Reason   string `json:"reason"`
		} `json:"terminated,omitempty"`
	} `json:"state"`
}

func statusOf(list []containerStatus, name string) containerStatus {
	for _, s := range list {
		if s.Name == name {
			return s
		}
	}
	return containerStatus{Name: name}
}

// stuck returns why the Pod will not get further on its own.
func (s *podStatus) stuck() string {
	for _, list := range [][]containerStatus{s.InitContainerStatuses, s.ContainerStatuses} {
		for _, c := range list {
			if w := c.State.Waiting; w != nil {
				switch w.Reason {
				case "ImagePullBackOff", "ErrImagePull", "ErrImageNeverPull", "InvalidImageName",
					"CreateContainerConfigError", "CreateContainerError", "RunContainerError":
					if w.Message != "" {
						return c.Name + ": " + w.Reason + ": " + w.Message
					}
					return c.Name + ": " + w.Reason
				}
			}
		}
	}
	return ""
}

const (
	containerGate     = "gate"
	containerAssemble = "assemble"
	containerWorkload = "workload"

	volumeGate   = "gate"
	volumeFiles  = "files"
	volumeChunks = "chunks"
)

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

func hardened(user, group *int64, readOnly bool) *securityContext {
	s := &securityContext{
		AllowPrivilegeEscalation: no(), Capabilities: &capabilities{Drop: []string{"ALL"}},
		RunAsUser: user, RunAsGroup: group,
	}
	if readOnly {
		s.ReadOnlyRootFilesystem = yes()
	}
	return s
}

func helperID() *int64 {
	id, _ := strconv.ParseInt(helperUser, 10, 64)
	return &id
}

// restricted is the base of every Pod of the platform.
func restricted() podSpec {
	var grace int64
	return podSpec{
		AutomountServiceAccountToken: no(), EnableServiceLinks: no(), RestartPolicy: "Never",
		TerminationGracePeriodSeconds: &grace,
		SecurityContext:               &podSecurityContext{RunAsNonRoot: yes(), SeccompProfile: &seccompProfile{Type: "RuntimeDefault"}},
	}
}

// workloadPod is the Pod of a workload: the start gate, and behind it the
// workload's container.
func (p *Platform) workloadPod(meta objectMeta, w *plan, nameservers, chunks []string) pod {
	spec := restricted()
	grace := int64(p.stopTimeout.Seconds())
	spec.TerminationGracePeriodSeconds = &grace
	spec.DNSPolicy, spec.DNSConfig = "None", &dnsConfig{Nameservers: nameservers}
	spec.NodeSelector = map[string]string{labelOS: w.target.OS, labelArch: w.target.Arch}
	maps.Copy(spec.NodeSelector, p.nodeSelector)
	spec.RuntimeClassName = p.runtimeClass
	if p.seccomp != "" {
		spec.SecurityContext.SeccompProfile = &seccompProfile{Type: "Localhost", LocalhostProfile: p.seccomp}
	}

	spec.Volumes = []volume{{Name: volumeGate, DownwardAPI: &downwardAPI{Items: []downwardItem{{
		Path: "input", FieldRef: fieldRef{FieldPath: "metadata.annotations['" + annotationGate + "']"},
	}}}}}
	var mounts []volumeMount
	if len(w.files) > 0 {
		sources := make([]projection, len(chunks))
		for i, name := range chunks {
			sources[i].ConfigMap = &struct {
				Name string `json:"name"`
			}{name}
		}
		spec.Volumes = append(spec.Volumes,
			volume{Name: volumeFiles, EmptyDir: &struct{}{}},
			volume{Name: volumeChunks, Projected: &projected{Sources: sources}})
		assembler := w.user
		if assembler == nil {
			assembler = helperID()
		}
		spec.InitContainers = append(spec.InitContainers, container{
			Name: containerAssemble, Image: p.helper,
			Command:         []string{binaryPath, gate.RoleAssemble, "--from", "/chunks", "--to", "/files"},
			SecurityContext: hardened(assembler, nil, true),
			VolumeMounts: []volumeMount{
				{Name: volumeChunks, MountPath: "/chunks", ReadOnly: true},
				{Name: volumeFiles, MountPath: "/files"},
			},
		})
		for i, f := range w.files {
			mounts = append(mounts, volumeMount{Name: volumeFiles, MountPath: f.path, SubPath: fileName(i), ReadOnly: true})
		}
	}
	spec.InitContainers = append(spec.InitContainers, container{
		Name: containerGate, Image: p.helper,
		Command: []string{
			binaryPath, gate.RoleGate, "--input", "/gate/input",
			"--rounds", strconv.Itoa(p.rounds), "--deadline", p.gateTimeout.String(),
		},
		Env: []envVar{{Name: gate.UIDEnv, ValueFrom: &valueFrom{FieldRef: &fieldRef{FieldPath: "metadata.uid"}}}},
		// The gate tries the network with the privileges of the workload.
		SecurityContext: hardened(helperID(), nil, true),
		VolumeMounts:    []volumeMount{{Name: volumeGate, MountPath: "/gate", ReadOnly: true}},
	})
	c := container{
		Name: containerWorkload, Image: w.image, Command: w.command, Env: w.env, WorkingDir: w.workDir,
		SecurityContext: hardened(w.user, w.group, w.readOnly), VolumeMounts: mounts,
	}
	limits := map[string]string{}
	for name, q := range map[string]string{"cpu": p.resources.CPU, "memory": p.resources.Memory, "ephemeral-storage": p.resources.EphemeralStorage} {
		if q != "" {
			limits[name] = q
		}
	}
	if len(limits) > 0 {
		c.Resources = &resources{Limits: limits}
	}
	spec.Containers = []container{c}
	return pod{APIVersion: "v1", Kind: "Pod", Metadata: meta, Spec: spec}
}

func fileName(i int) string { return "f" + strconv.Itoa(i) }

// The fields a workload's Pod may have when it is read back. Anything else was
// added by someone, and is refused.
func podFields() []string {
	return []string{
		"automountServiceAccountToken", "enableServiceLinks", "dnsPolicy", "dnsConfig", "restartPolicy",
		"terminationGracePeriodSeconds", "securityContext", "nodeName", "nodeSelector", "affinity",
		"runtimeClassName", "initContainers", "containers", "volumes", "serviceAccountName", "serviceAccount",
		"schedulerName", "tolerations", "priority", "priorityClassName", "preemptionPolicy", "overhead",
		"imagePullSecrets",
	}
}

func containerFields() []string {
	return []string{
		"name", "image", "command", "args", "env", "workingDir", "securityContext", "volumeMounts", "resources",
		"imagePullPolicy", "terminationMessagePath", "terminationMessagePolicy",
	}
}

// networkAnnotations ask a plugin such as Multus for networks besides the
// cluster's, which no policy of this module restricts.
func networkAnnotations() []string {
	return []string{"k8s.v1.cni.cncf.io/networks", "v1.multus-cni.io/default-network"}
}

// asAsked returns want if every limit of want is the same in got, whatever else
// got limits, and got if not.
func asAsked(got, want *resources) *resources {
	if want == nil {
		return nil
	}
	if got == nil {
		return nil
	}
	for name, q := range want.Limits {
		if !sameQuantity(got.Limits[name], q) {
			return got
		}
	}
	return want
}

// sameQuantity reports whether two Kubernetes quantities are the same amount,
// such as "1000m" and "1".
func sameQuantity(a, b string) bool {
	x, ok := quantity(a)
	y, also := quantity(b)
	return ok && also && x.Cmp(y) == 0
}

func quantity(s string) (*big.Rat, bool) {
	number := strings.TrimRight(s, "numkMGTPEKi")
	factor := new(big.Rat)
	switch suffix := s[len(number):]; suffix {
	case "":
		factor.SetInt64(1)
	case "n":
		factor.SetFrac64(1, 1_000_000_000)
	case "u":
		factor.SetFrac64(1, 1_000_000)
	case "m":
		factor.SetFrac64(1, 1000)
	default:
		decimal := map[string]int64{"k": 1, "M": 2, "G": 3, "T": 4, "P": 5, "E": 6}
		binary := map[string]uint{"Ki": 10, "Mi": 20, "Gi": 30, "Ti": 40, "Pi": 50, "Ei": 60}
		if n, ok := decimal[suffix]; ok {
			factor.SetInt(new(big.Int).Exp(big.NewInt(1000), big.NewInt(n), nil))
		} else if n, ok := binary[suffix]; ok {
			factor.SetInt(new(big.Int).Lsh(big.NewInt(1), n))
		} else {
			return nil, false
		}
	}
	v, ok := new(big.Rat).SetString(number)
	if !ok {
		return nil, false
	}
	return v.Mul(v, factor), true
}

var errChangedPod = errors.New("the Pod is not as it was created")

// samePod compares the Pod as the server has it with what was asked for.
func samePod(raw json.RawMessage, want pod, added map[string]string) error {
	var loose struct {
		Spec map[string]json.RawMessage `json:"spec"`
	}
	var got pod
	if err := errors.Join(json.Unmarshal(raw, &loose), json.Unmarshal(raw, &got)); err != nil {
		return fmt.Errorf("%w: %w", errChangedPod, err)
	}
	changed := func(what string) error { return fmt.Errorf("%w: %s", errChangedPod, what) }
	for key := range loose.Spec {
		if !slices.Contains(podFields(), key) {
			return changed("spec." + key)
		}
	}
	for _, key := range []string{"initContainers", "containers"} {
		var list []map[string]json.RawMessage
		if data, ok := loose.Spec[key]; ok {
			if err := json.Unmarshal(data, &list); err != nil {
				return changed(key)
			}
		}
		for _, c := range list {
			for field := range c {
				if !slices.Contains(containerFields(), field) {
					return changed(key + "." + field)
				}
			}
		}
	}
	for _, key := range networkAnnotations() {
		if _, ok := got.Metadata.Annotations[key]; ok {
			return changed("annotation " + key + ", which attaches another network")
		}
	}
	labels := maps.Clone(want.Metadata.Labels)
	maps.Copy(labels, added)
	if !maps.Equal(got.Metadata.Labels, labels) {
		return changed("labels")
	}
	g, w := got.Spec, want.Spec
	// The server fills in defaults.
	for _, list := range [][]container{g.InitContainers, g.Containers} {
		for i := range list {
			for _, e := range list[i].Env {
				if e.ValueFrom != nil && e.ValueFrom.FieldRef != nil {
					e.ValueFrom.FieldRef.APIVersion = ""
				}
			}
			if r := list[i].Resources; r != nil && len(r.Limits) == 0 {
				list[i].Resources = nil
			}
		}
	}
	for _, v := range g.Volumes {
		if v.DownwardAPI != nil {
			for i := range v.DownwardAPI.Items {
				v.DownwardAPI.Items[i].FieldRef.APIVersion = ""
			}
		}
	}
	// A LimitRange may add limits where none were asked for, and the server
	// writes quantities its own way.
	for i := range g.Containers {
		if i < len(w.Containers) {
			g.Containers[i].Resources = asAsked(g.Containers[i].Resources, w.Containers[i].Resources)
		}
	}
	for i := range g.InitContainers {
		g.InitContainers[i].Resources = nil
	}
	switch {
	case !reflect.DeepEqual(g.InitContainers, w.InitContainers):
		return changed("initContainers")
	case !reflect.DeepEqual(g.Containers, w.Containers):
		return changed("containers")
	case !reflect.DeepEqual(g.Volumes, w.Volumes):
		return changed("volumes")
	case !reflect.DeepEqual(g.SecurityContext, w.SecurityContext):
		return changed("securityContext")
	case !reflect.DeepEqual(g.DNSConfig, w.DNSConfig) || g.DNSPolicy != w.DNSPolicy:
		return changed("dns")
	case g.AutomountServiceAccountToken == nil || *g.AutomountServiceAccountToken ||
		g.EnableServiceLinks == nil || *g.EnableServiceLinks || g.RestartPolicy != w.RestartPolicy:
		return changed("token, service links or restart policy")
	case g.ServiceAccountName != "" && g.ServiceAccountName != "default":
		// [Network.Widening] judges policies by the account "default".
		return changed("serviceAccountName")
	case g.RuntimeClassName != w.RuntimeClassName:
		return changed("runtimeClassName")
	}
	// Mutating admission may add volumes of its own under allowed fields.
	var volumes []map[string]json.RawMessage
	if err := json.Unmarshal(loose.Spec["volumes"], &volumes); err != nil {
		return changed("volumes")
	}
	for _, v := range volumes {
		if len(v) != 2 {
			return changed("volume " + strings.Join(slices.Sorted(maps.Keys(v)), ","))
		}
	}
	return nil
}
