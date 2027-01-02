package docker

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
)

// The parts of the Engine API types that the package uses.

type engineInfo struct {
	ID              string
	Name            string
	ServerVersion   string
	Architecture    string
	OSType          string
	OperatingSystem string
	KernelVersion   string
	SecurityOptions []string
	DefaultRuntime  string
	PidsLimit       bool
	MemoryLimit     bool
	SwapLimit       bool
}

type imageInspect struct {
	ID           string `json:"Id"`
	Os           string
	Architecture string
	Variant      string
	Config       struct {
		Entrypoint []string
		Cmd        []string
		Volumes    map[string]struct{}
		Labels     map[string]string
		User       string
	}
}

type containerCreate struct {
	Image            string
	Entrypoint       []string          `json:",omitempty"`
	Cmd              []string          `json:",omitempty"`
	Env              []string          `json:",omitempty"`
	WorkingDir       string            `json:",omitempty"`
	User             string            `json:",omitempty"`
	Labels           map[string]string `json:",omitempty"`
	StopTimeout      *int              `json:",omitempty"`
	HostConfig       hostConfig
	NetworkingConfig *networkingConfig `json:",omitempty"`
}

type hostConfig struct {
	NetworkMode       string            `json:",omitempty"`
	CapAdd            []string          `json:",omitempty"`
	CapDrop           []string          `json:",omitempty"`
	SecurityOpt       []string          `json:",omitempty"`
	Privileged        bool              `json:",omitempty"`
	ReadonlyRootfs    bool              `json:",omitempty"`
	AutoRemove        bool              `json:",omitempty"`
	RestartPolicy     restartPolicy     `json:",omitzero"`
	PidMode           string            `json:",omitempty"`
	IpcMode           string            `json:",omitempty"`
	UTSMode           string            `json:",omitempty"`
	UsernsMode        string            `json:",omitempty"`
	CgroupnsMode      string            `json:",omitempty"`
	Binds             []string          `json:",omitempty"`
	VolumesFrom       []string          `json:",omitempty"`
	Mounts            []mount           `json:",omitempty"`
	Devices           []any             `json:",omitempty"`
	DeviceRequests    []any             `json:",omitempty"`
	DeviceCgroupRules []string          `json:",omitempty"`
	GroupAdd          []string          `json:",omitempty"`
	PortBindings      map[string]any    `json:",omitempty"`
	PublishAllPorts   bool              `json:",omitempty"`
	DNS               []string          `json:"Dns,omitempty"`
	DNSSearch         []string          `json:"DnsSearch,omitempty"`
	ExtraHosts        []string          `json:",omitempty"`
	Links             []string          `json:",omitempty"`
	Sysctls           map[string]string `json:",omitempty"`
	Tmpfs             map[string]string `json:",omitempty"`
	LogConfig         *logConfig        `json:",omitempty"`
	PidsLimit         *int64            `json:",omitempty"`
	Memory            int64             `json:",omitempty"`
	MemorySwap        int64             `json:",omitempty"`
	// The engine's own choices, read back only.
	Runtime       string   `json:",omitempty"`
	MaskedPaths   []string `json:",omitempty"`
	ReadonlyPaths []string `json:",omitempty"`
}

type logConfig struct {
	Type   string
	Config map[string]string
}

// inspectedHost is the host configuration as the engine holds it.
type inspectedHost struct {
	hostConfig
	// others are the settings that the platform does not know and that are
	// not empty.
	others []string
}

// harmless says whether the platform does not set a setting and it changes
// nothing of what a workload reaches.
func harmless(name string) bool {
	switch name {
	case "ShmSize", "Ulimits", "ConsoleSize", "Dns", "DnsSearch":
		return true
	}
	return false
}

// UnmarshalJSON reads the settings and notes those that the platform does not
// understand.
func (h *inspectedHost) UnmarshalJSON(content []byte) error {
	var all map[string]any
	if err := errors.Join(json.Unmarshal(content, &h.hostConfig), json.Unmarshal(content, &all)); err != nil {
		return fmt.Errorf("docker: host settings: %w", err)
	}
	known := reflect.TypeFor[hostConfig]()
	h.others = nil
	for name, value := range all {
		if _, ok := known.FieldByName(name); ok || harmless(name) || empty(value) {
			continue
		}
		h.others = append(h.others, name)
	}
	slices.Sort(h.others)
	return nil
}

// empty reports whether a setting asks for nothing.
func empty(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case bool:
		return !v
	case float64:
		return v == 0
	case string:
		return v == ""
	case []any:
		return !slices.ContainsFunc(v, func(x any) bool { return !empty(x) })
	case map[string]any:
		return len(v) == 0
	}
	return false
}

type restartPolicy struct {
	Name string
}

type mount struct {
	Type          string
	Source        string
	Target        string
	ReadOnly      bool
	VolumeOptions *volumeOptions `json:",omitempty"`
}

type volumeOptions struct {
	NoCopy  bool
	Subpath string `json:",omitempty"`
}

type networkingConfig struct {
	EndpointsConfig map[string]endpointConfig
}

type endpointConfig struct {
	IPAMConfig *endpointIPAM `json:",omitempty"`
}

type endpointIPAM struct {
	IPv4Address string `json:",omitempty"`
	IPv6Address string `json:",omitempty"`
}

type containerInspect struct {
	ID              string `json:"Id"`
	Name            string
	Image           string
	AppArmorProfile string
	State           struct {
		Status   string
		Running  bool
		Pid      int
		ExitCode int
	}
	Config struct {
		Labels      map[string]string
		User        string
		StopTimeout *int
	}
	HostConfig      inspectedHost
	Mounts          []mountPoint
	NetworkSettings struct {
		Networks map[string]struct {
			NetworkID string
			IPAddress string
		}
	}
}

type mountPoint struct {
	Type        string
	Name        string
	Destination string
	RW          bool
}

type networkCreate struct {
	Name       string
	Driver     string
	Internal   bool
	EnableIPv6 bool
	Options    map[string]string `json:",omitempty"`
	IPAM       ipam
	Labels     map[string]string
}

type ipam struct {
	Config []ipamConfig
}

type ipamConfig struct {
	Subnet  string
	Gateway string `json:",omitempty"`
}

type networkInspect struct {
	ID         string `json:"Id"`
	Name       string
	Created    string
	Driver     string
	Internal   bool
	EnableIPv6 bool
	Options    map[string]string
	IPAM       ipam
	Labels     map[string]string
	Containers map[string]struct {
		Name string
	}
}

type volumeCreate struct {
	Name   string
	Labels map[string]string
}

type created struct {
	ID string `json:"Id"`
}

type event struct {
	Type   string
	Action string
	Actor  struct {
		ID         string
		Attributes map[string]string
	}
}
