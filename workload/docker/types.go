package docker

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
		Labels map[string]string
	}
	HostConfig      hostConfig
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
