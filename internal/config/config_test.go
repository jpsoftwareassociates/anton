package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestResolvePathPrecedence(t *testing.T) {
	tmpRoot := t.TempDir()
	workDir := filepath.Join(tmpRoot, "work")
	homeDir := filepath.Join(tmpRoot, "home")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(homeDir, ".config", "anton"), 0o755); err != nil {
		t.Fatalf("mkdir home config dir: %v", err)
	}

	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	t.Chdir(workDir)

	userCfg := filepath.Join(homeDir, ".config", "anton", "cluster.yaml")
	cwdCfg := filepath.Join(workDir, "cluster.yaml")
	envCfg := filepath.Join(tmpRoot, "env-cluster.yaml")
	explicitCfg := filepath.Join(tmpRoot, "explicit-cluster.yaml")

	writeTempFile := func(p string) {
		t.Helper()
		if err := os.WriteFile(p, []byte("version: 1\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	// 1. None exist -> clear error.
	t.Setenv(envConfigPath, "")
	if _, err := ResolvePath(""); err == nil {
		t.Fatal("expected error when no config exists, got nil")
	} else if !strings.Contains(err.Error(), "cluster.yaml") {
		t.Fatalf("expected helpful error mentioning cluster.yaml, got: %v", err)
	}

	// 2. ~/.config/anton/cluster.yaml fallback.
	writeTempFile(userCfg)
	got, err := ResolvePath("")
	if err != nil {
		t.Fatalf("ResolvePath user fallback failed: %v", err)
	}
	if got != userCfg {
		t.Fatalf("got %q, want %q", got, userCfg)
	}

	// 3. ./cluster.yaml beats ~/.config/anton/cluster.yaml.
	writeTempFile(cwdCfg)
	got, err = ResolvePath("")
	if err != nil {
		t.Fatalf("ResolvePath cwd failed: %v", err)
	}
	if got != "cluster.yaml" {
		t.Fatalf("got %q, want %q", got, "cluster.yaml")
	}

	// 4. ANTON_CONFIG beats ./cluster.yaml.
	writeTempFile(envCfg)
	t.Setenv(envConfigPath, envCfg)
	got, err = ResolvePath("")
	if err != nil {
		t.Fatalf("ResolvePath env failed: %v", err)
	}
	if got != envCfg {
		t.Fatalf("got %q, want %q", got, envCfg)
	}

	// 5. Explicit --config beats ANTON_CONFIG.
	writeTempFile(explicitCfg)
	got, err = ResolvePath(explicitCfg)
	if err != nil {
		t.Fatalf("ResolvePath explicit failed: %v", err)
	}
	if got != explicitCfg {
		t.Fatalf("got %q, want %q", got, explicitCfg)
	}

	// 6. Tilde expansion in explicit path.
	got, err = ResolvePath("~/.config/anton/cluster.yaml")
	if err != nil {
		t.Fatalf("ResolvePath tilde explicit failed: %v", err)
	}
	if got != userCfg {
		t.Fatalf("got %q, want %q", got, userCfg)
	}

	// 7. Missing explicit path fails immediately without falling back.
	if _, err := ResolvePath(filepath.Join(tmpRoot, "does-not-exist.yaml")); err == nil {
		t.Fatal("expected error for missing explicit config path")
	}

	// 8. Missing ANTON_CONFIG fails immediately without falling back.
	t.Setenv(envConfigPath, filepath.Join(tmpRoot, "missing-env.yaml"))
	if _, err := ResolvePath(""); err == nil {
		t.Fatal("expected error for missing ANTON_CONFIG path")
	}

	// 9. Directory passed as explicit path fails.
	if _, err := ResolvePath(workDir); err == nil {
		t.Fatal("expected error when explicit path is a directory")
	}
}

// TestLoadExampleClusterEndToEnd is a Tier 2 behavioral proof loading the real
// repository examples/cluster.example.yaml and verifying all 3 example nodes.
func TestLoadExampleClusterEndToEnd(t *testing.T) {
	examplePath := filepath.Join("..", "..", "examples", "cluster.example.yaml")
	cfg, err := LoadFile(examplePath)
	if err != nil {
		t.Fatalf("LoadFile(%q) failed: %v", examplePath, err)
	}

	if cfg.Version != 1 {
		t.Fatalf("version = %d, want 1", cfg.Version)
	}
	if len(cfg.Nodes) != 3 {
		t.Fatalf("len(nodes) = %d, want 3", len(cfg.Nodes))
	}

	all, err := SelectNodes(cfg, nil, "")
	if err != nil {
		t.Fatalf("SelectNodes(all) failed: %v", err)
	}
	wantAll := []string{"anchor", "laptop", "workstation"}
	if !slices.Equal(all, wantAll) {
		t.Fatalf("SelectNodes(all) = %v, want %v", all, wantAll)
	}

	anchor := cfg.Nodes["anchor"]
	if anchor.Transport.Type != "cloudflared-ssh" || anchor.Transport.Host != "anchor-ssh.example.com" {
		t.Fatalf("unexpected anchor transport: %+v", anchor.Transport)
	}

	ws := cfg.Nodes["workstation"]
	if ws.Power == nil || ws.Power.MAC != "00:11:22:33:44:55" || ws.Power.RelayNode != "anchor" {
		t.Fatalf("unexpected workstation power config: %+v", ws.Power)
	}
	if ws.Workloads["worker"].Slots != 3 {
		t.Fatalf("workstation worker slots = %d, want 3", ws.Workloads["worker"].Slots)
	}

	laptop := cfg.Nodes["laptop"]
	if laptop.Transport.Type != "local" || laptop.Supervisor == nil || laptop.Supervisor.Type != "launchd" {
		t.Fatalf("unexpected laptop config: %+v", laptop)
	}
	if laptop.Workloads["worker"].Slots != 1 {
		t.Fatalf("laptop worker default slots = %d, want 1", laptop.Workloads["worker"].Slots)
	}

	relayTagged, err := SelectNodes(cfg, nil, "lan-relay")
	if err != nil {
		t.Fatalf("SelectNodes(tag=lan-relay) failed: %v", err)
	}
	if !slices.Equal(relayTagged, []string{"anchor"}) {
		t.Fatalf("SelectNodes(tag=lan-relay) = %v, want [anchor]", relayTagged)
	}
}

func TestParseNormalizationAndDefaults(t *testing.T) {
	raw := []byte(`
version: 1
nodes:
  gpu-box:
    transport:
      type: ssh
      target: ops@gpu-box
    power:
      driver: wol
      mac: AA-BB-CC-DD-EE-FF
    workloads:
      runner:
        type: exec
        command: ["/usr/local/bin/runner"]
`)

	cfg, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	node := cfg.Nodes["gpu-box"]
	if node.Power == nil {
		t.Fatal("expected power config to be present")
	}
	if node.Power.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("normalized MAC = %q, want aa:bb:cc:dd:ee:ff", node.Power.MAC)
	}
	if node.Power.Broadcast != "255.255.255.255" {
		t.Fatalf("default broadcast = %q, want 255.255.255.255", node.Power.Broadcast)
	}
	if node.Power.Port != 9 {
		t.Fatalf("default port = %d, want 9", node.Power.Port)
	}
	if node.Workloads["runner"].Slots != 1 {
		t.Fatalf("default slots = %d, want 1", node.Workloads["runner"].Slots)
	}
}

func TestParseFailureModes(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name:    "empty file",
			yaml:    "",
			wantErr: "empty",
		},
		{
			name:    "malformed yaml",
			yaml:    "version: 1\nnodes:\n  bad: [unterminated\n",
			wantErr: "decode yaml",
		},
		{
			name: "unknown top-level field",
			yaml: `
version: 1
unknown_key: true
nodes:
  a:
    transport:
      type: local
`,
			wantErr: "unknown_key",
		},
		{
			name: "unknown nested field",
			yaml: `
version: 1
nodes:
  a:
    transport:
      type: local
      bogus_field: 123
`,
			wantErr: "bogus_field",
		},
		{
			name: "duplicate node id",
			yaml: `
version: 1
nodes:
  a:
    transport:
      type: local
  a:
    transport:
      type: local
`,
			wantErr: "already defined",
		},
		{
			name: "multiple yaml documents",
			yaml: `
version: 1
nodes:
  a:
    transport:
      type: local
---
version: 1
`,
			wantErr: "multiple YAML documents",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}

	if _, err := LoadFile(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("expected LoadFile error for missing file")
	}
}

func TestValidateErrors(t *testing.T) {
	base := func() ClusterConfig {
		return ClusterConfig{
			Version: 1,
			Nodes: map[string]NodeConfig{
				"anchor": {
					Tags:      []string{"always-on"},
					Transport: TransportConfig{Type: "local"},
				},
			},
		}
	}

	tests := []struct {
		name    string
		mutate  func(*ClusterConfig)
		wantErr string
	}{
		{
			name:    "wrong version",
			mutate:  func(c *ClusterConfig) { c.Version = 2 },
			wantErr: "unsupported config version",
		},
		{
			name:    "empty nodes",
			mutate:  func(c *ClusterConfig) { c.Nodes = nil },
			wantErr: "at least one node",
		},
		{
			name: "invalid node id uppercase",
			mutate: func(c *ClusterConfig) {
				c.Nodes["BadNode"] = NodeConfig{Transport: TransportConfig{Type: "local"}}
			},
			wantErr: "invalid node id",
		},
		{
			name: "invalid node id leading dash",
			mutate: func(c *ClusterConfig) {
				c.Nodes["-bad"] = NodeConfig{Transport: TransportConfig{Type: "local"}}
			},
			wantErr: "invalid node id",
		},
		{
			name: "empty tag",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Tags = []string{"ok", "  "}
				c.Nodes["anchor"] = n
			},
			wantErr: "tags[1]",
		},
		{
			name: "invalid transport type",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Transport = TransportConfig{Type: "grpc"}
				c.Nodes["anchor"] = n
			},
			wantErr: "unsupported transport type",
		},
		{
			name: "ssh missing target",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Transport = TransportConfig{Type: "ssh"}
				c.Nodes["anchor"] = n
			},
			wantErr: "requires target",
		},
		{
			name: "cloudflared-ssh missing host",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Transport = TransportConfig{Type: "cloudflared-ssh"}
				c.Nodes["anchor"] = n
			},
			wantErr: "requires host",
		},
		{
			name: "unsupported power driver",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Power = &PowerConfig{Driver: "ipmi", MAC: "00:11:22:33:44:55"}
				c.Nodes["anchor"] = n
			},
			wantErr: "unsupported power driver",
		},
		{
			name: "invalid mac format dot notation",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Power = &PowerConfig{Driver: "wol", MAC: "0011.2233.4455"}
				c.Nodes["anchor"] = n
			},
			wantErr: "invalid mac address",
		},
		{
			name: "invalid mac mixed separators",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Power = &PowerConfig{Driver: "wol", MAC: "00:11-22:33:44:55"}
				c.Nodes["anchor"] = n
			},
			wantErr: "invalid mac address",
		},
		{
			name: "invalid mac bad hex",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Power = &PowerConfig{Driver: "wol", MAC: "zz:11:22:33:44:55"}
				c.Nodes["anchor"] = n
			},
			wantErr: "invalid mac address",
		},
		{
			name: "invalid broadcast ipv6",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Power = &PowerConfig{Driver: "wol", MAC: "00:11:22:33:44:55", Broadcast: "::1"}
				c.Nodes["anchor"] = n
			},
			wantErr: "invalid broadcast IPv4",
		},
		{
			name: "invalid port too high",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Power = &PowerConfig{Driver: "wol", MAC: "00:11:22:33:44:55", Port: 65536}
				c.Nodes["anchor"] = n
			},
			wantErr: "invalid port",
		},
		{
			name: "invalid port negative",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Power = &PowerConfig{Driver: "wol", MAC: "00:11:22:33:44:55", Port: -1}
				c.Nodes["anchor"] = n
			},
			wantErr: "invalid port",
		},
		{
			name: "invalid wake_timeout parse error",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Power = &PowerConfig{Driver: "wol", MAC: "00:11:22:33:44:55", WakeTimeout: "forever"}
				c.Nodes["anchor"] = n
			},
			wantErr: "invalid wake_timeout",
		},
		{
			name: "invalid wake_timeout non-positive",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Power = &PowerConfig{Driver: "wol", MAC: "00:11:22:33:44:55", WakeTimeout: "0s"}
				c.Nodes["anchor"] = n
			},
			wantErr: "duration must be positive",
		},
		{
			name: "dangling relay_node",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Power = &PowerConfig{Driver: "wol", MAC: "00:11:22:33:44:55", RelayNode: "ghost"}
				c.Nodes["anchor"] = n
			},
			wantErr: "unknown relay_node",
		},
		{
			name: "self relay_node",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Power = &PowerConfig{Driver: "wol", MAC: "00:11:22:33:44:55", RelayNode: "anchor"}
				c.Nodes["anchor"] = n
			},
			wantErr: "cannot reference the node itself",
		},
		{
			name: "negative guardrail",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Guardrails = &GuardrailConfig{MinFreeDiskGiB: -5}
				c.Nodes["anchor"] = n
			},
			wantErr: "min_free_disk_gib",
		},
		{
			name: "unsupported supervisor",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Supervisor = &SupervisorConfig{Type: "openrc"}
				c.Nodes["anchor"] = n
			},
			wantErr: "unsupported supervisor type",
		},
		{
			name: "unsupported workload type",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Workloads = map[string]WorkloadConfig{"w": {Type: "pod"}}
				c.Nodes["anchor"] = n
			},
			wantErr: "unsupported workload type",
		},
		{
			name: "service workload missing unit",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Workloads = map[string]WorkloadConfig{"w": {Type: "service"}}
				c.Nodes["anchor"] = n
			},
			wantErr: "requires unit",
		},
		{
			name: "exec workload missing command",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Workloads = map[string]WorkloadConfig{"w": {Type: "exec"}}
				c.Nodes["anchor"] = n
			},
			wantErr: "requires non-empty command",
		},
		{
			name: "workload negative slots",
			mutate: func(c *ClusterConfig) {
				n := c.Nodes["anchor"]
				n.Workloads = map[string]WorkloadConfig{"w": {Type: "service", Unit: "a.service", Slots: -2}}
				c.Nodes["anchor"] = n
			},
			wantErr: "slots -2 must be >= 0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base()
			tc.mutate(&cfg)
			err := Validate(cfg)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestSelectNodes(t *testing.T) {
	cfg := ClusterConfig{
		Version: 1,
		Nodes: map[string]NodeConfig{
			"charlie": {Tags: []string{"gpu", "linux"}, Transport: TransportConfig{Type: "local"}},
			"alpha":   {Tags: []string{"linux"}, Transport: TransportConfig{Type: "local"}},
			"bravo":   {Tags: []string{"gpu"}, Transport: TransportConfig{Type: "local"}},
		},
	}

	gotAll, err := SelectNodes(cfg, nil, "")
	if err != nil {
		t.Fatalf("SelectNodes(all): %v", err)
	}
	if !slices.Equal(gotAll, []string{"alpha", "bravo", "charlie"}) {
		t.Fatalf("got %v, want [alpha bravo charlie]", gotAll)
	}

	gotNames, err := SelectNodes(cfg, []string{"charlie", "alpha", "charlie"}, "")
	if err != nil {
		t.Fatalf("SelectNodes(names): %v", err)
	}
	if !slices.Equal(gotNames, []string{"alpha", "charlie"}) {
		t.Fatalf("got %v, want [alpha charlie]", gotNames)
	}

	gotTag, err := SelectNodes(cfg, nil, "gpu")
	if err != nil {
		t.Fatalf("SelectNodes(tag=gpu): %v", err)
	}
	if !slices.Equal(gotTag, []string{"bravo", "charlie"}) {
		t.Fatalf("got %v, want [bravo charlie]", gotTag)
	}

	gotBoth, err := SelectNodes(cfg, []string{"charlie", "alpha"}, "gpu")
	if err != nil {
		t.Fatalf("SelectNodes(names+tag): %v", err)
	}
	if !slices.Equal(gotBoth, []string{"charlie"}) {
		t.Fatalf("got %v, want [charlie]", gotBoth)
	}

	if _, err := SelectNodes(cfg, []string{"missing"}, ""); err == nil {
		t.Fatal("expected error for unknown node")
	}
	if _, err := SelectNodes(cfg, nil, "nonexistent"); err == nil {
		t.Fatal("expected error for empty tag match")
	}
	if _, err := SelectNodes(cfg, []string{"alpha"}, "gpu"); err == nil {
		t.Fatal("expected error for empty intersection of names and tag")
	}
	if _, err := SelectNodes(ClusterConfig{}, nil, ""); err == nil {
		t.Fatal("expected error when cluster has no nodes")
	}
}
