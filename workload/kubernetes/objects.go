package kubernetes

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

// The labels and annotations of what the platform creates.
const (
	labelPrefix     = "go-x-workload/prefix"
	labelInstance   = kube.LabelInstance
	labelGeneration = "go-x-workload/generation"
	// labelNonce is new for every Prepare, so that Close and a failed Prepare
	// remove their own objects only.
	labelNonce = "go-x-workload/nonce"
	labelPart  = "go-x-workload/part"

	annotationID         = "go-x-workload/id"
	annotationGeneration = "go-x-workload/generation"
	annotationPorts      = "go-x-workload/ports"
	annotationGate       = "go-x-workload/gate"

	labelOS   = "kubernetes.io/os"
	labelArch = "kubernetes.io/arch"
)

// The parts of a generation, and the endings of their names.
const (
	partAnchor   = "anchor"
	partWorkload = "workload"
	partControl  = "control"
	partPeer     = "neighbor"
	partFiles    = "files"
	partService  = "service"
	partPort     = "port"

	suffixControl = "-ctl"
	suffixHost    = "-host"
	suffixPeer    = "-peer"
	suffixCanary  = "-cny"
)

// portName begins the name of the ConfigMap that reserves a target port. It is
// the same for every name prefix: programs that share a namespace of gateways
// must not hand out a port twice.
const portName = "gox-port-"

const (
	binaryPath = "/podgate"
	// helperUser runs the helpers.
	helperUser = "65532"
)

type objectMeta struct {
	Name                       string            `json:"name,omitempty"`
	Namespace                  string            `json:"namespace,omitempty"`
	UID                        string            `json:"uid,omitempty"`
	Labels                     map[string]string `json:"labels,omitempty"`
	Annotations                map[string]string `json:"annotations,omitempty"`
	OwnerReferences            []ownerReference  `json:"ownerReferences,omitempty"`
	CreationTimestamp          string            `json:"creationTimestamp,omitempty"`
	DeletionTimestamp          string            `json:"deletionTimestamp,omitempty"`
	DeletionGracePeriodSeconds *int64            `json:"deletionGracePeriodSeconds,omitempty"`
}

type ownerReference struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
}

type object struct {
	APIVersion string     `json:"apiVersion,omitempty"`
	Kind       string     `json:"kind,omitempty"`
	Metadata   objectMeta `json:"metadata"`
}

type configMap struct {
	object
	Data       map[string]string `json:"data,omitempty"`
	BinaryData map[string][]byte `json:"binaryData,omitempty"`
}

type service struct {
	object
	Spec serviceSpec `json:"spec"`
}

type serviceSpec struct {
	Selector       map[string]string `json:"selector,omitempty"`
	Ports          []servicePort     `json:"ports,omitempty"`
	IPFamilyPolicy string            `json:"ipFamilyPolicy,omitempty"`
	ClusterIP      string            `json:"clusterIP,omitempty"`
	ClusterIPs     []string          `json:"clusterIPs,omitempty"`
}

type servicePort struct {
	Name       string `json:"name,omitempty"`
	Protocol   string `json:"protocol,omitempty"`
	Port       uint16 `json:"port"`
	TargetPort any    `json:"targetPort,omitempty"`
}

type node struct {
	object
	Spec struct {
		Unschedulable bool `json:"unschedulable"`
		Taints        []struct {
			Effect string `json:"effect"`
		} `json:"taints"`
	} `json:"spec"`
	Status struct {
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

// usable reports whether an ordinary Pod can run on the node.
func (n *node) usable() bool {
	if n.Spec.Unschedulable || n.Metadata.Labels[labelOS] != "linux" {
		return false
	}
	for _, t := range n.Spec.Taints {
		if t.Effect == "NoSchedule" || t.Effect == "NoExecute" {
			return false
		}
	}
	for _, c := range n.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

// nameOf derives the name of a generation, so that a name can be checked
// against what an object says about itself.
func nameOf(prefix, id string, generation int64) string {
	sum := sha256.Sum256([]byte(prefix + "\x00" + id + "\x00" + strconv.FormatInt(generation, 10)))
	return prefix + "-" + hex.EncodeToString(sum[:8])
}

func random() string {
	var b [12]byte
	_, _ = rand.Read(b[:]) // never fails
	return hex.EncodeToString(b[:])
}

// generation is the identity of the objects of one Prepare.
type generation struct {
	name       string
	id         string // empty for a validation
	generation int64
	nonce      string
}

func (p *Platform) labels(g generation, part string) map[string]string {
	return map[string]string{
		labelPrefix:     p.prefix,
		labelInstance:   g.name,
		labelGeneration: strconv.FormatInt(g.generation, 10),
		labelNonce:      g.nonce,
		labelPart:       part,
	}
}

func (p *Platform) meta(g generation, part, name, namespace string, owner Owner) objectMeta {
	m := objectMeta{
		Name: name, Namespace: namespace, Labels: p.labels(g, part),
		Annotations: map[string]string{annotationID: g.id, annotationGeneration: strconv.FormatInt(g.generation, 10)},
	}
	if owner.UID != "" {
		m.OwnerReferences = []ownerReference{{APIVersion: owner.APIVersion, Kind: owner.Kind, Name: owner.Name, UID: owner.UID}}
	}
	return m
}

// claimed reads the generation that the metadata of an object says it belongs
// to, and reports whether its labels, its annotations and the derived name
// agree.
func (p *Platform) claimed(m *objectMeta) (generation, bool) {
	n, err := strconv.ParseInt(m.Annotations[annotationGeneration], 10, 64)
	g := generation{
		name: m.Labels[labelInstance], id: m.Annotations[annotationID], generation: n, nonce: m.Labels[labelNonce],
	}
	if err != nil || m.Labels[labelPrefix] != p.prefix || g.nonce == "" ||
		m.Labels[labelGeneration] != strconv.FormatInt(n, 10) {
		return generation{}, false
	}
	// The name of a validation is not derived from an ID.
	if g.id == "" {
		return g, strings.HasPrefix(g.name, p.prefix+"-v")
	}
	return g, g.name == nameOf(p.prefix, g.id, n)
}
