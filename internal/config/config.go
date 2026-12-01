// Package config defines the declarative cluster inventory schema (cluster.yaml).
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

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

const (
	defaultConfigFilename = "cluster.yaml"
	envConfigPath         = "ANTON_CONFIG"
)

// ResolvePath discovers the cluster configuration file using precedence:
// explicit (--config) > ANTON_CONFIG env > ./cluster.yaml > ~/.config/anton/cluster.yaml.
func ResolvePath(explicit string) (string, error) {
	if explicit != "" {
		resolved := expandHome(explicit)
		if err := ensureReadableFile(resolved); err != nil {
			return "", fmt.Errorf("config path %q: %w", explicit, err)
		}
		return resolved, nil
	}

	if env := os.Getenv(envConfigPath); env != "" {
		resolved := expandHome(env)
		if err := ensureReadableFile(resolved); err != nil {
			return "", fmt.Errorf("%s %q: %w", envConfigPath, env, err)
		}
		return resolved, nil
	}

	if err := ensureReadableFile(defaultConfigFilename); err == nil {
		return defaultConfigFilename, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("config path %q: %w", defaultConfigFilename, err)
	}

	userDisplay := "~/.config/anton/" + defaultConfigFilename
	home, homeErr := os.UserHomeDir()
	if homeErr == nil && home != "" {
		userPath := filepath.Join(home, ".config", "anton", defaultConfigFilename)
		if err := ensureReadableFile(userPath); err == nil {
			return userPath, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("config path %q: %w", userPath, err)
		}
		userDisplay = userPath
	}

	return "", fmt.Errorf("cluster config not found (checked ./%s and %s; pass --config or set %s)",
		defaultConfigFilename, userDisplay, envConfigPath)
}

// LoadFile reads, strictly decodes, normalizes, and validates a cluster config file.
func LoadFile(path string) (ClusterConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ClusterConfig{}, fmt.Errorf("read config %q: %w", path, err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return ClusterConfig{}, fmt.Errorf("load config %q: %w", path, err)
	}
	return cfg, nil
}

// Parse strictly decodes YAML bytes (rejecting unknown fields and multi-document
// trailing data), validates the schema, and applies canonical defaults.
func Parse(data []byte) (ClusterConfig, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)

	var cfg ClusterConfig
	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return ClusterConfig{}, errors.New("config is empty: version 1 and at least one node are required")
		}
		return ClusterConfig{}, fmt.Errorf("decode yaml: %w", err)
	}

	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return ClusterConfig{}, errors.New("unexpected multiple YAML documents in config")
		}
		return ClusterConfig{}, fmt.Errorf("decode trailing yaml: %w", err)
	}

	if err := Validate(cfg); err != nil {
		return ClusterConfig{}, err
	}
	normalizeDefaults(&cfg)
	return cfg, nil
}

// SelectNodes returns deterministically sorted node IDs matching names and/or tag.
// If both names and tag are empty, all configured node IDs are returned.
func SelectNodes(cfg ClusterConfig, names []string, tag string) ([]string, error) {
	if len(cfg.Nodes) == 0 {
		return nil, errors.New("no nodes configured")
	}

	var candidates []string
	if len(names) > 0 {
		seen := make(map[string]struct{}, len(names))
		for _, name := range names {
			if _, ok := cfg.Nodes[name]; !ok {
				return nil, fmt.Errorf("unknown node %q", name)
			}
			if _, dup := seen[name]; !dup {
				seen[name] = struct{}{}
				candidates = append(candidates, name)
			}
		}
	} else {
		candidates = make([]string, 0, len(cfg.Nodes))
		for id := range cfg.Nodes {
			candidates = append(candidates, id)
		}
	}

	if tag != "" {
		filtered := candidates[:0]
		for _, id := range candidates {
			if slices.Contains(cfg.Nodes[id].Tags, tag) {
				filtered = append(filtered, id)
			}
		}
		if len(filtered) == 0 {
			if len(names) > 0 {
				return nil, fmt.Errorf("no selected nodes match tag %q", tag)
			}
			return nil, fmt.Errorf("no nodes match tag %q", tag)
		}
		candidates = filtered
	}

	slices.Sort(candidates)
	return candidates, nil
}

func ensureReadableFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return errors.New("is a directory, expected a file")
	}
	return nil
}

func expandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if path == "~" {
				return home
			}
			return filepath.Join(home, path[2:])
		}
	}
	return path
}
