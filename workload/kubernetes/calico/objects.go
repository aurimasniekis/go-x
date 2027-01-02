package calico

import "encoding/json"

type meta struct {
	Name              string            `json:"name,omitempty"`
	Namespace         string            `json:"namespace,omitempty"`
	UID               string            `json:"uid,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	OwnerReferences   []ownerReference  `json:"ownerReferences,omitempty"`
	DeletionTimestamp string            `json:"deletionTimestamp,omitempty"`
}

type ownerReference struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
}

type networkPolicy struct {
	APIVersion string     `json:"apiVersion,omitempty"`
	Kind       string     `json:"kind,omitempty"`
	Metadata   meta       `json:"metadata"`
	Spec       policySpec `json:"spec"`
}

type policySpec struct {
	PodSelector labelSelector `json:"podSelector"`
	PolicyTypes []string      `json:"policyTypes,omitempty"`
	Ingress     []rule        `json:"ingress,omitempty"`
	Egress      []rule        `json:"egress,omitempty"`
}

type labelSelector struct {
	MatchLabels      map[string]string `json:"matchLabels,omitempty"`
	MatchExpressions []expression      `json:"matchExpressions,omitempty"`
}

type expression struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values,omitempty"`
}

type rule struct {
	From  []peer `json:"from,omitempty"`
	To    []peer `json:"to,omitempty"`
	Ports []port `json:"ports,omitempty"`
}

type peer struct {
	NamespaceSelector *labelSelector  `json:"namespaceSelector,omitempty"`
	PodSelector       *labelSelector  `json:"podSelector,omitempty"`
	IPBlock           json.RawMessage `json:"ipBlock,omitempty"`
}

type port struct {
	Protocol string `json:"protocol,omitempty"`
	Port     any    `json:"port,omitempty"`
	EndPort  int    `json:"endPort,omitempty"`
}

// calicoPolicy is a GlobalNetworkPolicy or a NetworkPolicy of Calico.
type calicoPolicy struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		Selector          string       `json:"selector"`
		NamespaceSelector string       `json:"namespaceSelector"`
		Ingress           []calicoRule `json:"ingress"`
		Egress            []calicoRule `json:"egress"`
	} `json:"spec"`
}

type calicoRule struct {
	Action      string `json:"action"`
	Destination struct {
		Ports []any `json:"ports"`
	} `json:"destination"`
}

// tier is a Tier of Calico.
type tier struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		DefaultAction string `json:"defaultAction"`
	} `json:"spec"`
}

// networkSet is a NetworkSet, a GlobalNetworkSet or a HostEndpoint of Calico.
type networkSet struct {
	Metadata meta `json:"metadata"`

	kind string
}

// adminPolicy is a policy of policy.networking.k8s.io.
type adminPolicy struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		Ingress []struct {
			Action string `json:"action"`
		} `json:"ingress"`
		Egress []struct {
			Action string `json:"action"`
		} `json:"egress"`
	} `json:"spec"`
}

type serviceObject struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		Selector map[string]string `json:"selector"`
		Ports    []struct {
			Protocol   string `json:"protocol"`
			Port       int    `json:"port"`
			TargetPort any    `json:"targetPort"`
		} `json:"ports"`
	} `json:"spec"`
}

type podObject struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		HostNetwork        bool   `json:"hostNetwork"`
		ServiceAccountName string `json:"serviceAccountName"`
	} `json:"spec"`
}
