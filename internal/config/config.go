// Package config defines the declarative cluster inventory schema (cluster.yaml).
package config

// ClusterConfig is the root declarative inventory for an Anton cluster.
type ClusterConfig struct {
	Version int                   `yaml:"version"`
	Nodes   map[string]NodeConfig `yaml:"nodes"`
}

// NodeConfig describes a single machine in the cluster, its transport,
// optional power/wake settings, safety guardrails, OS supervisor, and workloads.
type NodeConfig struct {
	Tags       []string                  `yaml:"tags,omitempty"`
	Transport  TransportConfig           `yaml:"transport"`
	Power      *PowerConfig              `yaml:"power,omitempty"`
	Guardrails *GuardrailConfig          `yaml:"guardrails,omitempty"`
	Supervisor *SupervisorConfig         `yaml:"supervisor,omitempty"`
	Workloads  map[string]WorkloadConfig `yaml:"workloads,omitempty"`
}

// TransportConfig selects and configures a Transport driver.
type TransportConfig struct {
	Type   string `yaml:"type"` // e.g., "local", "ssh", "cloudflared-ssh"
	Target string `yaml:"target,omitempty"`
	Host   string `yaml:"host,omitempty"`
	User   string `yaml:"user,omitempty"`
}

// PowerConfig configures wake-on-demand for a node.
type PowerConfig struct {
	Driver      string `yaml:"driver"` // e.g., "wol"
	MAC         string `yaml:"mac,omitempty"`
	Broadcast   string `yaml:"broadcast,omitempty"`
	Port        int    `yaml:"port,omitempty"`
	RelayNode   string `yaml:"relay_node,omitempty"`
	WakeTimeout string `yaml:"wake_timeout,omitempty"`
}

// GuardrailConfig declares host headroom thresholds enforced before starting workloads.
type GuardrailConfig struct {
	MinFreeDiskGiB  int  `yaml:"min_free_disk_gib,omitempty"`
	MinFreeRAMMiB   int  `yaml:"min_free_ram_mib,omitempty"`
	MinFreeSwapMiB  int  `yaml:"min_free_swap_mib,omitempty"`
	RequiresACPower bool `yaml:"requires_ac_power,omitempty"`
}

// SupervisorConfig selects the OS supervisor driver for the node.
type SupervisorConfig struct {
	Type string `yaml:"type"` // e.g., "systemd-user", "launchd", "exec"
}

// WorkloadConfig declares a workload attached to a node.
type WorkloadConfig struct {
	Type       string            `yaml:"type"` // e.g., "service", "exec", or plugin type
	Unit       string            `yaml:"unit,omitempty"`
	Slots      int               `yaml:"slots,omitempty"`
	DrainLatch string            `yaml:"drain_latch,omitempty"`
	Command    []string          `yaml:"command,omitempty"`
	Options    map[string]string `yaml:"options,omitempty"`
}
