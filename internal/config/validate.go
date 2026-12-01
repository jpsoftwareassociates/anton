package config

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	defaultWoLBroadcast = "255.255.255.255"
	defaultWoLPort      = 9
	defaultWorkloadSlot = 1
)

var nodeIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// Validate verifies all structural, identifier, transport, power, guardrail,
// supervisor, and workload invariants of a ClusterConfig.
func Validate(cfg ClusterConfig) error {
	if cfg.Version != 1 {
		return fmt.Errorf("unsupported config version %d: expected 1", cfg.Version)
	}
	if len(cfg.Nodes) == 0 {
		return errors.New("config must define at least one node")
	}

	nodeIDs := make([]string, 0, len(cfg.Nodes))
	for id := range cfg.Nodes {
		nodeIDs = append(nodeIDs, id)
	}
	slices.Sort(nodeIDs)

	for _, id := range nodeIDs {
		if !nodeIDPattern.MatchString(id) {
			return fmt.Errorf("invalid node id %q: must match %s", id, nodeIDPattern.String())
		}
		if err := validateNode(id, cfg.Nodes[id], cfg.Nodes); err != nil {
			return fmt.Errorf("node %q: %w", id, err)
		}
	}
	return nil
}

func validateNode(id string, node NodeConfig, allNodes map[string]NodeConfig) error {
	for i, tag := range node.Tags {
		if strings.TrimSpace(tag) == "" {
			return fmt.Errorf("tags[%d] must not be empty", i)
		}
	}

	if err := validateTransport(node.Transport); err != nil {
		return fmt.Errorf("transport: %w", err)
	}

	if node.Power != nil {
		if err := validatePower(id, node.Power, allNodes); err != nil {
			return fmt.Errorf("power: %w", err)
		}
	}

	if node.Guardrails != nil {
		if err := validateGuardrails(node.Guardrails); err != nil {
			return fmt.Errorf("guardrails: %w", err)
		}
	}

	if node.Supervisor != nil {
		if err := validateSupervisor(node.Supervisor); err != nil {
			return fmt.Errorf("supervisor: %w", err)
		}
	}

	if len(node.Workloads) > 0 {
		wIDs := make([]string, 0, len(node.Workloads))
		for wID := range node.Workloads {
			wIDs = append(wIDs, wID)
		}
		slices.Sort(wIDs)
		for _, wID := range wIDs {
			if strings.TrimSpace(wID) == "" {
				return errors.New("workload id must not be empty")
			}
			if err := validateWorkload(node.Workloads[wID]); err != nil {
				return fmt.Errorf("workload %q: %w", wID, err)
			}
		}
	}

	return nil
}

func validateTransport(t TransportConfig) error {
	switch t.Type {
	case "local":
		return nil
	case "ssh":
		if strings.TrimSpace(t.Target) == "" {
			return errors.New("ssh transport requires target")
		}
		return nil
	case "cloudflared-ssh":
		if strings.TrimSpace(t.Host) == "" {
			return errors.New("cloudflared-ssh transport requires host")
		}
		return nil
	default:
		return fmt.Errorf("unsupported transport type %q (expected local, ssh, or cloudflared-ssh)", t.Type)
	}
}

func validatePower(nodeID string, p *PowerConfig, allNodes map[string]NodeConfig) error {
	if p.Driver != "wol" {
		return fmt.Errorf("unsupported power driver %q (expected wol)", p.Driver)
	}

	if _, err := normalizeMAC(p.MAC); err != nil {
		return err
	}

	if p.Broadcast != "" {
		addr, err := netip.ParseAddr(p.Broadcast)
		if err != nil || !addr.Is4() {
			return fmt.Errorf("invalid broadcast IPv4 address %q", p.Broadcast)
		}
	}

	if p.Port != 0 && (p.Port < 1 || p.Port > 65535) {
		return fmt.Errorf("invalid port %d: must be in 1..65535", p.Port)
	}

	if p.WakeTimeout != "" {
		d, err := time.ParseDuration(p.WakeTimeout)
		if err != nil {
			return fmt.Errorf("invalid wake_timeout %q: %w", p.WakeTimeout, err)
		}
		if d <= 0 {
			return fmt.Errorf("invalid wake_timeout %q: duration must be positive", p.WakeTimeout)
		}
	}

	if p.RelayNode != "" {
		if p.RelayNode == nodeID {
			return fmt.Errorf("relay_node %q cannot reference the node itself", p.RelayNode)
		}
		if _, ok := allNodes[p.RelayNode]; !ok {
			return fmt.Errorf("unknown relay_node %q", p.RelayNode)
		}
	}

	return nil
}

func validateGuardrails(g *GuardrailConfig) error {
	if g.MinFreeDiskGiB < 0 {
		return fmt.Errorf("min_free_disk_gib %d must be non-negative", g.MinFreeDiskGiB)
	}
	if g.MinFreeRAMMiB < 0 {
		return fmt.Errorf("min_free_ram_mib %d must be non-negative", g.MinFreeRAMMiB)
	}
	if g.MinFreeSwapMiB < 0 {
		return fmt.Errorf("min_free_swap_mib %d must be non-negative", g.MinFreeSwapMiB)
	}
	return nil
}

func validateSupervisor(s *SupervisorConfig) error {
	switch s.Type {
	case "systemd-user", "launchd", "exec":
		return nil
	default:
		return fmt.Errorf("unsupported supervisor type %q (expected systemd-user, launchd, or exec)", s.Type)
	}
}

func validateWorkload(w WorkloadConfig) error {
	switch w.Type {
	case "service":
		if strings.TrimSpace(w.Unit) == "" {
			return errors.New("service workload requires unit")
		}
	case "exec":
		if len(w.Command) == 0 || strings.TrimSpace(w.Command[0]) == "" {
			return errors.New("exec workload requires non-empty command")
		}
	default:
		return fmt.Errorf("unsupported workload type %q (expected service or exec)", w.Type)
	}

	if w.Slots < 0 {
		return fmt.Errorf("slots %d must be >= 0", w.Slots)
	}
	return nil
}

func normalizeDefaults(cfg *ClusterConfig) {
	for id, node := range cfg.Nodes {
		if node.Power != nil {
			if normMAC, err := normalizeMAC(node.Power.MAC); err == nil {
				node.Power.MAC = normMAC
			}
			if node.Power.Broadcast == "" {
				node.Power.Broadcast = defaultWoLBroadcast
			}
			if node.Power.Port == 0 {
				node.Power.Port = defaultWoLPort
			}
		}
		for wID, w := range node.Workloads {
			if w.Slots == 0 {
				w.Slots = defaultWorkloadSlot
				node.Workloads[wID] = w
			}
		}
		cfg.Nodes[id] = node
	}
}

func normalizeMAC(mac string) (string, error) {
	if mac == "" {
		return "", errors.New("mac address is required")
	}

	var sep string
	switch {
	case strings.Contains(mac, ":") && !strings.Contains(mac, "-"):
		sep = ":"
	case strings.Contains(mac, "-") && !strings.Contains(mac, ":"):
		sep = "-"
	default:
		return "", fmt.Errorf("invalid mac address %q: expected 6 hex octets separated by ':' or '-'", mac)
	}

	parts := strings.Split(mac, sep)
	if len(parts) != 6 {
		return "", fmt.Errorf("invalid mac address %q: expected 6 octets, got %d", mac, len(parts))
	}

	for i, part := range parts {
		if len(part) != 2 || !isHexByte(part[0]) || !isHexByte(part[1]) {
			return "", fmt.Errorf("invalid mac address %q: invalid octet %q at index %d", mac, part, i)
		}
	}

	return strings.ToLower(strings.Join(parts, ":")), nil
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}
