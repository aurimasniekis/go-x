---
title: Access rights
weight: 20
summary: The rights of the platform's account, and who may write what.
---

## The platform's account

The following is everything the platform needs, for the namespaces
`workloads`, `controls` and `gateways`, and an account in `platform`. The
integration suite applies exactly this block and runs the platform with that
account's token.

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: platform
  namespace: platform
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: gox-platform
rules:
  - apiGroups: [""]
    resources: [namespaces]
    resourceNames: [workloads, controls, gateways]
    verbs: [get]
  - apiGroups: [""]
    resources: [nodes]
    verbs: [get, list]
  - apiGroups: [crd.projectcalico.org, projectcalico.org]
    resources: [globalnetworkpolicies, felixconfigurations]
    verbs: [get, list, watch]
  # Read only, and needed because each can widen what a policy allows: a tier
  # "default" that passes, and network sets (in any namespace) and host
  # endpoints that the selectors of a policy match. Without them the preflight
  # refuses.
  - apiGroups: [crd.projectcalico.org, projectcalico.org]
    resources: [tiers, globalnetworksets, networksets, hostendpoints]
    verbs: [get, list, watch]
  - apiGroups: [crd.projectcalico.org, projectcalico.org]
    resources: [clusterinformations]
    verbs: [get]
  # The platform asks the server which versions of this API it serves. Where it
  # serves one, every policy of it has to be listed.
  - apiGroups: [policy.networking.k8s.io]
    resources: [adminnetworkpolicies, baselineadminnetworkpolicies, clusternetworkpolicies]
    verbs: [get, list, watch]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: gox-platform
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: gox-platform}
subjects: [{kind: ServiceAccount, name: platform, namespace: platform}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: gox-platform
  namespace: workloads
rules:
  - apiGroups: [""]
    resources: [pods]
    verbs: [get, list, watch, create, patch, delete]
  - apiGroups: [""]
    resources: [configmaps]
    verbs: [get, list, create, delete]
  - apiGroups: [""]
    resources: [pods/log]
    verbs: [get]
  - apiGroups: [networking.k8s.io]
    resources: [networkpolicies]
    verbs: [get, list, watch, create, delete]
  - apiGroups: [crd.projectcalico.org, projectcalico.org]
    resources: [networkpolicies]
    verbs: [get, list, watch]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: gox-platform
  namespace: workloads
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: gox-platform}
subjects: [{kind: ServiceAccount, name: platform, namespace: platform}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: gox-platform
  namespace: controls
rules:
  - apiGroups: [""]
    resources: [pods, configmaps]
    verbs: [get, list, create, delete]
  - apiGroups: [""]
    resources: [pods/log]
    verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: gox-platform
  namespace: controls
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: gox-platform}
subjects: [{kind: ServiceAccount, name: platform, namespace: platform}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: gox-platform
  namespace: gateways
rules:
  - apiGroups: [""]
    resources: [services, configmaps]
    verbs: [get, list, create, delete]
  - apiGroups: [""]
    resources: [pods]
    verbs: [get, list]
  - apiGroups: [networking.k8s.io]
    resources: [networkpolicies]
    verbs: [get, list, watch, create, delete]
  - apiGroups: [crd.projectcalico.org, projectcalico.org]
    resources: [networkpolicies]
    verbs: [get, list, watch]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: gox-platform
  namespace: gateways
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: gox-platform}
subjects: [{kind: ServiceAccount, name: platform, namespace: platform}]
---
# Felix's environment, including the ConfigMap that the manifest of Calico
# takes variables from, and the Services of the API server and the cluster's DNS.
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: gox-platform
  namespace: kube-system
rules:
  - apiGroups: [apps]
    resources: [daemonsets]
    resourceNames: [calico-node]
    verbs: [get, list, watch]
  - apiGroups: [""]
    resources: [services]
    resourceNames: [kube-dns]
    verbs: [get]
  - apiGroups: [""]
    resources: [configmaps]
    resourceNames: [kubernetes-services-endpoint]
    verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: gox-platform
  namespace: kube-system
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: gox-platform}
subjects: [{kind: ServiceAccount, name: platform, namespace: platform}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: gox-platform
  namespace: default
rules:
  - apiGroups: [""]
    resources: [services]
    resourceNames: [kubernetes]
    verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: gox-platform
  namespace: default
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: gox-platform}
subjects: [{kind: ServiceAccount, name: platform, namespace: platform}]
```

A resource that may not be listed makes the platform refuse, never pass: it
could hold a policy that widens access.

If you use `WithHostControl`, grant this in the namespace you name, `nodes`
here, as well. It has to admit a privileged Pod, so no one else should have
rights in it, and it cannot be the workload, control or gateway namespace.
**An account that can create Pods there is root on every node**:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: gox-platform
  namespace: nodes
rules:
  - apiGroups: [""]
    resources: [pods, configmaps]
    verbs: [get, list, create, delete]
  - apiGroups: [""]
    resources: [pods/log]
    verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: gox-platform
  namespace: nodes
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: gox-platform}
subjects: [{kind: ServiceAccount, name: platform, namespace: platform}]
```

## What a stolen account can do

Treat the account's token like the keys of the platform. Whoever has it can:

- delete workloads, their policies and the gateway's ingress policies. The
  platform breaks a running workload when it finds that, which takes until the
  watch or the next check;
- create Pods in the workload and control namespaces. Both enforce
  `restricted`, so they are not privileged, but a Pod of the control namespace
  has no egress policy and so reaches whatever the cluster lets it. A Pod can
  mount the Secrets and ConfigMaps of its namespace and run as any of its
  service accounts: keep neither there;
- add a NetworkPolicy in the workload or gateway namespace that widens what a
  workload or anyone else reaches;
- read what every workload was given in its injected files;
- create Services in the gateway's namespace;
- with the rights of `WithHostControl`, create privileged Pods: it is then
  **root on every node of the cluster**. `WithNodeCanary` needs no such right.

## Who else may write

The workload namespace belongs to the platform. Only its account may create or
change:

- NetworkPolicies and Calico policies: another policy that selects a workload
  adds to what it may reach;
- Pods: a Pod with a workload's labels is admitted to that workload's ports on
  the gateway;
- labels and annotations of Pods: they decide which policies apply, and the
  start gate is released through an annotation;
- ConfigMaps: they own the objects of a workload and hold its injected files.

Calico's tiers, its NetworkSets in **every** namespace, its GlobalNetworkSets and
its HostEndpoints widen what a policy allows as well; leave writing them to
cluster administrators.

The same holds for the platform's objects in the gateway and control
namespaces. Cluster-wide policies (Calico `GlobalNetworkPolicy`,
`policy.networking.k8s.io`) are for cluster administrators only; the platform
refuses or breaks a workload that one of them could widen.

Injected files are stored in ConfigMaps. Everyone who may read ConfigMaps in
the workload namespace can read them, so they must not hold secrets.

The workload and the control namespace must enforce the Pod Security Standard
`restricted`, and the platform refuses where one does not:

```sh
kubectl label namespace workloads controls pod-security.kubernetes.io/enforce=restricted
```
