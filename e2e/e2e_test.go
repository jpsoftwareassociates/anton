package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jpsoftwareassociates/anton/internal/engine"
	"github.com/jpsoftwareassociates/anton/internal/supervisor"
)

var antonBinPath string

func TestMain(m *testing.M) {
	tmpDir, err := os.MkdirTemp("", "anton-e2e-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e setup: create temp dir: %v\n", err)
		os.Exit(1)
	}

	binName := "anton"
	if runtime.GOOS == "windows" {
		binName = "anton.exe"
	}
	antonBinPath = filepath.Join(tmpDir, binName)

	buildCmd := exec.Command("go", "build", "-o", antonBinPath, "../cmd/anton")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "e2e setup: go build ../cmd/anton failed: %v\n%s\n", err, string(out))
		_ = os.RemoveAll(tmpDir)
		os.Exit(1)
	}

	code := m.Run()
	_ = os.RemoveAll(tmpDir)
	os.Exit(code)
}

func runAnton(t *testing.T, envOverrides map[string]string, args ...string) (string, string, int) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, antonBinPath, args...)
	if len(envOverrides) > 0 {
		cmd.Env = mergeEnv(os.Environ(), envOverrides)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err == nil {
		return stdout.String(), stderr.String(), 0
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.String(), stderr.String(), exitErr.ExitCode()
	}

	t.Fatalf("exec anton %v failed unexpectedly: %v (stderr: %s)", args, err, stderr.String())
	return "", "", -1
}

func mergeEnv(base []string, overrides map[string]string) []string {
	envMap := make(map[string]string, len(base)+len(overrides))
	for _, entry := range base {
		if k, v, ok := strings.Cut(entry, "="); ok {
			envMap[k] = v
		}
	}
	for k, v := range overrides {
		envMap[k] = v
	}
	out := make([]string, 0, len(envMap))
	for k, v := range envMap {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

func TestE2EVersionAndHelp(t *testing.T) {
	stdout, stderr, code := runAnton(t, nil, "version")
	if code != 0 {
		t.Fatalf("anton version exited %d (stderr: %s)", code, stderr)
	}
	if !strings.HasPrefix(stdout, "anton ") {
		t.Fatalf("expected 'anton ' prefix, got %q", stdout)
	}

	stdout, stderr, code = runAnton(t, nil, "help")
	if code != 0 || stdout == "" {
		t.Fatalf("anton help failed: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
}

func TestE2EListExampleCluster(t *testing.T) {
	exampleCfg := filepath.Join("..", "examples", "cluster.example.yaml")

	stdout, stderr, code := runAnton(t, nil, "list", "--config", exampleCfg, "--json")
	if code != 0 {
		t.Fatalf("anton list --json failed (%d): %s", code, stderr)
	}

	var summaries []engine.NodeSummary
	if err := json.Unmarshal([]byte(stdout), &summaries); err != nil {
		t.Fatalf("unmarshal list JSON: %v\nstdout:\n%s", err, stdout)
	}
	if len(summaries) != 3 {
		t.Fatalf("expected 3 example nodes, got %d: %+v", len(summaries), summaries)
	}

	byNode := make(map[string]engine.NodeSummary, len(summaries))
	for _, s := range summaries {
		byNode[s.Node] = s
	}

	anchor, ok := byNode["anchor"]
	if !ok {
		t.Fatal("missing node 'anchor'")
	}
	if !slices.Equal(anchor.Tags, []string{"linux", "always-on", "lan-relay"}) ||
		anchor.Transport != "cloudflared-ssh" || anchor.Supervisor != "systemd-user" {
		t.Fatalf("unexpected anchor summary: %+v", anchor)
	}

	workstation, ok := byNode["workstation"]
	if !ok {
		t.Fatal("missing node 'workstation'")
	}
	if !slices.Equal(workstation.Tags, []string{"wsl2", "gpu", "high-ram"}) ||
		workstation.Transport != "ssh" || workstation.Power != "wol" ||
		workstation.RelayNode != "anchor" || workstation.Supervisor != "systemd-user" ||
		len(workstation.Workloads) != 1 || workstation.Workloads[0].Slots != 3 {
		t.Fatalf("unexpected workstation summary: %+v", workstation)
	}

	laptop, ok := byNode["laptop"]
	if !ok {
		t.Fatal("missing node 'laptop'")
	}
	if !slices.Equal(laptop.Tags, []string{"darwin_arm64", "burst"}) ||
		laptop.Transport != "local" || laptop.Supervisor != "launchd" ||
		len(laptop.Workloads) != 1 || laptop.Workloads[0].Type != "exec" {
		t.Fatalf("unexpected laptop summary: %+v", laptop)
	}

	// Verify tag filtering against real example config.
	stdout, stderr, code = runAnton(t, nil, "list", "--config", exampleCfg, "--tag", "gpu", "--json")
	if code != 0 {
		t.Fatalf("anton list --tag gpu failed (%d): %s", code, stderr)
	}
	var gpuNodes []engine.NodeSummary
	if err := json.Unmarshal([]byte(stdout), &gpuNodes); err != nil {
		t.Fatalf("unmarshal gpu tag JSON: %v", err)
	}
	if len(gpuNodes) != 1 || gpuNodes[0].Node != "workstation" {
		t.Fatalf("expected [workstation] for --tag gpu, got %+v", gpuNodes)
	}
}

func TestE2EWakeLoopbackMagicPacket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh probe helper requires sh")
	}

	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback UDP: %v", err)
	}
	defer func() {
		_ = pc.Close()
	}()

	udpAddr := pc.LocalAddr().(*net.UDPAddr)

	tmpDir := t.TempDir()
	binDir := filepath.Join(tmpDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir binDir: %v", err)
	}

	readyFile := filepath.Join(tmpDir, "node-ready")
	sshShim := filepath.Join(binDir, "ssh")
	shimScript := fmt.Sprintf("#!/bin/sh\nif [ -f '%s' ]; then\n  exit 0\nfi\nexit 255\n", readyFile)
	if err := os.WriteFile(sshShim, []byte(shimScript), 0o755); err != nil {
		t.Fatalf("write ssh shim: %v", err)
	}

	cfgPath := filepath.Join(tmpDir, "cluster.yaml")
	cfgYAML := fmt.Sprintf(`version: 1
nodes:
  wakebox:
    tags: [wol, e2e]
    transport:
      type: ssh
      target: wakebox.e2e.invalid
    power:
      driver: wol
      mac: "AA:BB:CC:DD:EE:FF"
      broadcast: "127.0.0.1"
      port: %d
      wake_timeout: 5s
`, udpAddr.Port)
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatalf("write cluster.yaml: %v", err)
	}

	env := map[string]string{
		"PATH": binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}

	// Dry-run must plan wake without transmitting any UDP packet.
	stdout, stderr, code := runAnton(t, env, "wake", "--config", cfgPath, "--dry-run", "--json", "wakebox")
	if code != 0 {
		t.Fatalf("anton wake --dry-run failed (%d): %s", code, stderr)
	}
	var dryResults []engine.WakeResult
	if err := json.Unmarshal([]byte(stdout), &dryResults); err != nil {
		t.Fatalf("unmarshal dry-run wake JSON: %v\nstdout:\n%s", err, stdout)
	}
	if len(dryResults) != 1 || dryResults[0].Action != "would-wake" || !dryResults[0].DryRun {
		t.Fatalf("unexpected dry-run wake result: %+v", dryResults)
	}

	type udpCapture struct {
		data []byte
		err  error
	}
	captureCh := make(chan udpCapture, 1)
	go func() {
		if err := pc.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			captureCh <- udpCapture{err: err}
			return
		}
		buf := make([]byte, 512)
		n, _, readErr := pc.ReadFrom(buf)
		if readErr != nil {
			captureCh <- udpCapture{err: readErr}
			return
		}
		pkt := slices.Clone(buf[:n])
		// Mark the simulated sleeping node awake so WaitReady probe succeeds on next poll.
		if writeErr := os.WriteFile(readyFile, []byte("awake\n"), 0o644); writeErr != nil {
			captureCh <- udpCapture{err: writeErr}
			return
		}
		captureCh <- udpCapture{data: pkt}
	}()

	stdout, stderr, code = runAnton(t, env, "wake", "--config", cfgPath, "--json", "wakebox")
	if code != 0 {
		t.Fatalf("anton wake failed (%d): %s\nstdout:\n%s", code, stderr, stdout)
	}

	capRes := <-captureCh
	if capRes.err != nil {
		t.Fatalf("capture UDP magic packet failed: %v", capRes.err)
	}
	if len(capRes.data) != 102 {
		t.Fatalf("magic packet length = %d bytes, want 102", len(capRes.data))
	}
	for i := 0; i < 6; i++ {
		if capRes.data[i] != 0xFF {
			t.Fatalf("magic packet sync byte[%d] = 0x%02x, want 0xff", i, capRes.data[i])
		}
	}
	wantMAC := []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF}
	for rep := 0; rep < 16; rep++ {
		start := 6 + rep*6
		gotMAC := capRes.data[start : start+6]
		if !slices.Equal(gotMAC, wantMAC) {
			t.Fatalf("magic packet MAC repetition %d = %x, want %x", rep, gotMAC, wantMAC)
		}
	}

	var wakeResults []engine.WakeResult
	if err := json.Unmarshal([]byte(stdout), &wakeResults); err != nil {
		t.Fatalf("unmarshal wake JSON: %v\nstdout:\n%s", err, stdout)
	}
	if len(wakeResults) != 1 || wakeResults[0].Node != "wakebox" || wakeResults[0].Action != "woken" || !wakeResults[0].Reachable {
		t.Fatalf("unexpected wake result: %+v", wakeResults)
	}

	// Second wake when node is already reachable should skip WoL dispatch.
	stdout, stderr, code = runAnton(t, env, "wake", "--config", cfgPath, "--json", "wakebox")
	if code != 0 {
		t.Fatalf("second anton wake failed (%d): %s", code, stderr)
	}
	wakeResults = nil
	if err := json.Unmarshal([]byte(stdout), &wakeResults); err != nil {
		t.Fatalf("unmarshal second wake JSON: %v", err)
	}
	if len(wakeResults) != 1 || wakeResults[0].Action != "already-reachable" || !wakeResults[0].Reachable {
		t.Fatalf("expected already-reachable on second wake, got %+v", wakeResults)
	}
}

func TestE2ELocalExecLifecycleAndStalePIDRecovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell exec lifecycle requires sh/sleep")
	}

	tmpDir := t.TempDir()
	homeDir := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		t.Fatalf("mkdir homeDir: %v", err)
	}
	env := map[string]string{"HOME": homeDir}

	cfgPath := filepath.Join(tmpDir, "cluster.yaml")
	cfgYAML := `version: 1
nodes:
  localbox:
    tags: [local, e2e]
    transport:
      type: local
    guardrails:
      min_free_disk_gib: 1
      min_free_ram_mib: 1
    supervisor:
      type: exec
    workloads:
      worker:
        type: exec
        command: ["sleep", "60"]
        drain_latch: "~/.local/state/anton/e2e-worker.drain"
`
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatalf("write cluster.yaml: %v", err)
	}

	t.Cleanup(func() {
		_, _, _ = runAnton(t, env, "off", "--config", cfgPath)
	})

	stateDir := filepath.Join(homeDir, ".local", "state", "anton")
	latchPath := filepath.Join(stateDir, "e2e-worker.drain")

	// 1. up -> starts real subprocess and writes PID file.
	stdout, stderr, code := runAnton(t, env, "up", "--config", cfgPath, "--json", "localbox")
	if code != 0 {
		t.Fatalf("anton up failed (%d): %s\nstdout:\n%s", code, stderr, stdout)
	}
	var upRes []engine.ActionResult
	if err := json.Unmarshal([]byte(stdout), &upRes); err != nil {
		t.Fatalf("unmarshal up JSON: %v", err)
	}
	if len(upRes) != 1 || upRes[0].Operation != "up" || len(upRes[0].Workloads) != 1 || upRes[0].Workloads[0].Action != "started" {
		t.Fatalf("unexpected up result: %+v", upRes)
	}

	pidPath, pid := readSinglePIDFile(t, stateDir)
	if !isPIDAlive(pid) {
		t.Fatalf("expected started process PID %d to be alive", pid)
	}

	// 2. status -> running.
	st := readSingleNodeStatus(t, env, cfgPath, "localbox")
	if !st.Reachable || len(st.Workloads) != 1 ||
		st.Workloads[0].State != supervisor.StateRunning ||
		st.Workloads[0].ActiveSlots != 1 ||
		st.Workloads[0].Draining {
		t.Fatalf("expected running workload status, got %+v", st)
	}

	// 3. drain -> creates drain latch while keeping process alive.
	stdout, stderr, code = runAnton(t, env, "drain", "--config", cfgPath, "--json", "localbox")
	if code != 0 {
		t.Fatalf("anton drain failed (%d): %s", code, stderr)
	}
	var drainRes []engine.ActionResult
	if err := json.Unmarshal([]byte(stdout), &drainRes); err != nil {
		t.Fatalf("unmarshal drain JSON: %v", err)
	}
	if len(drainRes) != 1 || drainRes[0].Workloads[0].Action != "drained" {
		t.Fatalf("unexpected drain result: %+v", drainRes)
	}
	if _, err := os.Stat(latchPath); err != nil {
		t.Fatalf("expected drain latch file at %q: %v", latchPath, err)
	}
	if !isPIDAlive(pid) {
		t.Fatalf("drain must not kill active process PID %d", pid)
	}

	st = readSingleNodeStatus(t, env, cfgPath, "localbox")
	if st.Workloads[0].State != supervisor.StateDraining || !st.Workloads[0].Draining || st.Workloads[0].ActiveSlots != 1 {
		t.Fatalf("expected draining workload status, got %+v", st)
	}

	// 4. off -> terminates process and removes PID file.
	stdout, stderr, code = runAnton(t, env, "off", "--config", cfgPath, "--json", "localbox")
	if code != 0 {
		t.Fatalf("anton off failed (%d): %s", code, stderr)
	}
	var offRes []engine.ActionResult
	if err := json.Unmarshal([]byte(stdout), &offRes); err != nil {
		t.Fatalf("unmarshal off JSON: %v", err)
	}
	if len(offRes) != 1 || offRes[0].Workloads[0].Action != "stopped" {
		t.Fatalf("unexpected off result: %+v", offRes)
	}
	if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected PID file %q removed after off, stat err=%v", pidPath, err)
	}
	waitPIDDead(t, pid)

	st = readSingleNodeStatus(t, env, cfgPath, "localbox")
	if st.Workloads[0].State != supervisor.StateStopped || st.Workloads[0].ActiveSlots != 0 || st.Workloads[0].Draining {
		t.Fatalf("expected stopped workload status after off, got %+v", st)
	}

	// 5. Stale-PID hibernation recovery check:
	// Start workload, SIGKILL the process externally (simulating sleep/hibernation),
	// and verify `anton status` cleans up the stale PID file and reports stopped.
	_, stderr, code = runAnton(t, env, "up", "--config", cfgPath, "--json", "localbox")
	if code != 0 {
		t.Fatalf("re-up before stale-PID check failed (%d): %s", code, stderr)
	}
	if _, err := os.Stat(latchPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected up to clear stale drain latch %q, stat err=%v", latchPath, err)
	}

	pidPath, deadPID := readSinglePIDFile(t, stateDir)
	proc, err := os.FindProcess(deadPID)
	if err != nil {
		t.Fatalf("FindProcess(%d): %v", deadPID, err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatalf("Kill(%d): %v", deadPID, err)
	}
	waitPIDDead(t, deadPID)

	st = readSingleNodeStatus(t, env, cfgPath, "localbox")
	if st.Workloads[0].State != supervisor.StateStopped || st.Workloads[0].ActiveSlots != 0 {
		t.Fatalf("expected stopped status after stale PID cleanup, got %+v", st)
	}
	if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale PID file %q removed by anton status, stat err=%v", pidPath, err)
	}

	// Verify fresh `anton up` recovers cleanly after stale PID cleanup.
	_, stderr, code = runAnton(t, env, "up", "--config", cfgPath, "--json", "localbox")
	if code != 0 {
		t.Fatalf("recovery anton up failed (%d): %s", code, stderr)
	}
	st = readSingleNodeStatus(t, env, cfgPath, "localbox")
	if st.Workloads[0].State != supervisor.StateRunning || st.Workloads[0].ActiveSlots != 1 {
		t.Fatalf("expected running workload after recovery up, got %+v", st)
	}
}

func TestE2EFailureModes(t *testing.T) {
	exampleCfg := filepath.Join("..", "examples", "cluster.example.yaml")

	// 1. Unknown node ID.
	_, stderr, code := runAnton(t, nil, "status", "--config", exampleCfg, "missing-node")
	if code == 0 || !strings.Contains(stderr, "unknown node") {
		t.Fatalf("expected non-zero exit + unknown node error, got code=%d stderr=%q", code, stderr)
	}

	// 2. Invalid config files (unknown field, malformed YAML, missing file).
	tmpDir := t.TempDir()
	unknownKeyCfg := filepath.Join(tmpDir, "unknown-key.yaml")
	if err := os.WriteFile(unknownKeyCfg, []byte("version: 1\nunknown_field: true\nnodes: {}\n"), 0o644); err != nil {
		t.Fatalf("write unknown-key.yaml: %v", err)
	}
	_, stderr, code = runAnton(t, nil, "list", "--config", unknownKeyCfg)
	if code == 0 || stderr == "" {
		t.Fatalf("expected non-zero exit + error for unknown YAML key, got code=%d stderr=%q", code, stderr)
	}

	malformedCfg := filepath.Join(tmpDir, "malformed.yaml")
	if err := os.WriteFile(malformedCfg, []byte("version: [\n"), 0o644); err != nil {
		t.Fatalf("write malformed.yaml: %v", err)
	}
	_, stderr, code = runAnton(t, nil, "list", "--config", malformedCfg)
	if code == 0 || stderr == "" {
		t.Fatalf("expected non-zero exit + error for malformed YAML, got code=%d stderr=%q", code, stderr)
	}

	_, stderr, code = runAnton(t, nil, "list", "--config", filepath.Join(tmpDir, "does-not-exist.yaml"))
	if code == 0 || stderr == "" {
		t.Fatalf("expected non-zero exit + error for missing config, got code=%d stderr=%q", code, stderr)
	}

	// 3. Unmet guardrail blocked without --force and allowed with --force.
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell exec guardrail enforcement test requires sh/sleep")
	}

	homeDir := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		t.Fatalf("mkdir homeDir: %v", err)
	}
	env := map[string]string{"HOME": homeDir}

	guardrailCfg := filepath.Join(tmpDir, "guardrail.yaml")
	guardrailYAML := `version: 1
nodes:
  gated:
    tags: [local, guardrail-e2e]
    transport:
      type: local
    guardrails:
      min_free_disk_gib: 99999999
    supervisor:
      type: exec
    workloads:
      sleeper:
        type: exec
        command: ["sleep", "60"]
`
	if err := os.WriteFile(guardrailCfg, []byte(guardrailYAML), 0o644); err != nil {
		t.Fatalf("write guardrail.yaml: %v", err)
	}

	t.Cleanup(func() {
		_, _, _ = runAnton(t, env, "off", "--config", guardrailCfg)
	})

	stdout, stderr, code := runAnton(t, env, "up", "--config", guardrailCfg, "--json", "gated")
	if code == 0 {
		t.Fatal("expected non-zero exit when guardrail threshold is unmet without --force")
	}
	if !strings.Contains(stderr, "guardrail") {
		t.Fatalf("expected guardrail error on stderr, got %q", stderr)
	}
	var blockedRes []engine.ActionResult
	if err := json.Unmarshal([]byte(stdout), &blockedRes); err != nil {
		t.Fatalf("unmarshal blocked up JSON: %v\nstdout:\n%s", err, stdout)
	}
	if len(blockedRes) != 1 || len(blockedRes[0].Guardrails) == 0 || blockedRes[0].Guardrails[0].Passed {
		t.Fatalf("expected failed guardrail evaluation in JSON output, got %+v", blockedRes)
	}
	stateDir := filepath.Join(homeDir, ".local", "state", "anton")
	if matches, _ := filepath.Glob(filepath.Join(stateDir, "*.pid")); len(matches) != 0 {
		t.Fatalf("expected zero PID files when guardrail blocked up, found %v", matches)
	}

	// Override with --force -> workload starts cleanly.
	stdout, stderr, code = runAnton(t, env, "up", "--config", guardrailCfg, "--force", "--json", "gated")
	if code != 0 {
		t.Fatalf("expected up --force to succeed, got code=%d stderr=%q", code, stderr)
	}
	var forcedRes []engine.ActionResult
	if err := json.Unmarshal([]byte(stdout), &forcedRes); err != nil {
		t.Fatalf("unmarshal forced up JSON: %v", err)
	}
	if len(forcedRes) != 1 || !forcedRes[0].Forced || len(forcedRes[0].Workloads) != 1 || forcedRes[0].Workloads[0].Action != "started" {
		t.Fatalf("unexpected forced up result: %+v", forcedRes)
	}
	_, _ = readSinglePIDFile(t, stateDir)
}

func readSingleNodeStatus(t *testing.T, env map[string]string, cfgPath, nodeID string) engine.NodeStatus {
	t.Helper()
	stdout, stderr, code := runAnton(t, env, "status", "--config", cfgPath, "--json", nodeID)
	if code != 0 {
		t.Fatalf("anton status %s failed (%d): %s\nstdout:\n%s", nodeID, code, stderr, stdout)
	}
	var statuses []engine.NodeStatus
	if err := json.Unmarshal([]byte(stdout), &statuses); err != nil {
		t.Fatalf("unmarshal status JSON: %v\nstdout:\n%s", err, stdout)
	}
	if len(statuses) != 1 || statuses[0].Node != nodeID {
		t.Fatalf("expected single status for %q, got %+v", nodeID, statuses)
	}
	return statuses[0]
}

func readSinglePIDFile(t *testing.T, stateDir string) (string, int) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(stateDir, "*.pid"))
	if err != nil {
		t.Fatalf("glob PID files in %q: %v", stateDir, err)
	}
	if len(matches) != 1 {
		t.Fatalf("expected 1 PID file in %q, found %v", stateDir, matches)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("read PID file %q: %v", matches[0], err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid PID %q in %q: %v", string(raw), matches[0], err)
	}
	return matches[0], pid
}

func isPIDAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func waitPIDDead(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !isPIDAlive(pid) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("process PID %d is still alive after timeout", pid)
}
