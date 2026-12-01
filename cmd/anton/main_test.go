package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jpsoftwareassociates/anton/internal/engine"
	"github.com/jpsoftwareassociates/anton/internal/supervisor"
)

func TestRunVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"version"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d (stderr: %s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "anton ") {
		t.Fatalf("expected version output to contain 'anton ', got %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected empty stderr, got %q", stderr.String())
	}
}

func TestRunHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}, {"-h"}, {"--help"}, {"help", "up"}, {"up", "--help"}} {
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("args=%v: expected exit code 0, got %d (stderr: %s)", args, code, stderr.String())
		}
		if stdout.Len() == 0 {
			t.Fatalf("args=%v: expected non-empty help output", args)
		}
	}
}

func TestRunUnknownCommandAndInvalidFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"does-not-exist"}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit code for unknown command, got 0")
	}
	if !strings.Contains(stderr.String(), "unknown command") {
		t.Fatalf("expected unknown command message on stderr, got %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"list", "--force"}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit code for --force on list")
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"status", "--unknown-flag"}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit code for unknown flag")
	}
}

func TestRunListJSONAndSelectionErrors(t *testing.T) {
	exampleCfg := filepath.Join("..", "..", "examples", "cluster.example.yaml")

	var stdout, stderr bytes.Buffer
	code := run([]string{"list", "--config", exampleCfg, "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("list --json failed with %d: %s", code, stderr.String())
	}

	var summaries []engine.NodeSummary
	if err := json.Unmarshal(stdout.Bytes(), &summaries); err != nil {
		t.Fatalf("unmarshal list JSON failed: %v\noutput:\n%s", err, stdout.String())
	}
	if len(summaries) != 3 {
		t.Fatalf("len(summaries) = %d, want 3", len(summaries))
	}
	gotNodes := []string{summaries[0].Node, summaries[1].Node, summaries[2].Node}
	if !slices.Equal(gotNodes, []string{"anchor", "laptop", "workstation"}) {
		t.Fatalf("nodes = %v, want [anchor laptop workstation]", gotNodes)
	}

	// Flags after positional node ID must work seamlessly.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"list", "laptop", "--config", exampleCfg, "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("list laptop --config ... --json failed (%d): %s", code, stderr.String())
	}
	summaries = nil
	if err := json.Unmarshal(stdout.Bytes(), &summaries); err != nil {
		t.Fatalf("unmarshal single-node list JSON: %v", err)
	}
	if len(summaries) != 1 || summaries[0].Node != "laptop" {
		t.Fatalf("got summaries %+v, want [laptop]", summaries)
	}

	// Tag filter.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"list", "--config", exampleCfg, "--tag", "lan-relay", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("list --tag failed (%d): %s", code, stderr.String())
	}
	summaries = nil
	if err := json.Unmarshal(stdout.Bytes(), &summaries); err != nil {
		t.Fatalf("unmarshal tag list JSON: %v", err)
	}
	if len(summaries) != 1 || summaries[0].Node != "anchor" {
		t.Fatalf("got tag summaries %+v, want [anchor]", summaries)
	}

	// Unknown node -> non-zero exit code.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"status", "--config", exampleCfg, "missing-node"}, &stdout, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "unknown node") {
		t.Fatalf("expected non-zero exit + unknown node error, got code=%d stderr=%q", code, stderr.String())
	}

	// Empty tag match -> non-zero exit code.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"wake", "--config", exampleCfg, "--tag", "nonexistent-tag"}, &stdout, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "nonexistent-tag") {
		t.Fatalf("expected non-zero exit + tag error, got code=%d stderr=%q", code, stderr.String())
	}
}

func TestRunInvalidAndMissingConfigs(t *testing.T) {
	tmpDir := t.TempDir()
	badPath := filepath.Join(tmpDir, "bad.yaml")
	if err := os.WriteFile(badPath, []byte("version: 1\nunknown_key: true\nnodes: {}\n"), 0o644); err != nil {
		t.Fatalf("write bad config: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"list", "--config", badPath}, &stdout, &stderr)
	if code == 0 {
		t.Fatal("expected non-zero exit code for invalid config")
	}
	if stderr.Len() == 0 {
		t.Fatal("expected error message on stderr for invalid config")
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"list", "--config", filepath.Join(tmpDir, "missing.yaml")}, &stdout, &stderr)
	if code == 0 {
		t.Fatal("expected non-zero exit code for missing config")
	}
}

func TestRunDryRunAndForceFlags(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell exec lifecycle requires sh/sleep")
	}

	tmpDir := t.TempDir()
	homeDir := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	t.Setenv("HOME", homeDir)

	cfgPath := filepath.Join(tmpDir, "cluster.yaml")
	cfgYAML := `version: 1
nodes:
  localbox:
    tags: [local, ci]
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
        drain_latch: "~/.local/state/anton/sleeper.drain"
`
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatalf("write cluster.yaml: %v", err)
	}

	t.Cleanup(func() {
		var out, errBuf bytes.Buffer
		_ = run([]string{"off", "--config", cfgPath}, &out, &errBuf)
	})

	// 1. up without --force must fail on impossible guardrail threshold.
	var stdout, stderr bytes.Buffer
	code := run([]string{"up", "--config", cfgPath, "--json", "localbox"}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit code when guardrail fails without --force")
	}
	if !strings.Contains(stderr.String(), "guardrail") {
		t.Fatalf("expected guardrail failure on stderr, got %q", stderr.String())
	}
	var failRes []engine.ActionResult
	if err := json.Unmarshal(stdout.Bytes(), &failRes); err != nil {
		t.Fatalf("expected valid JSON result on failed guardrail --json, got err=%v out=%q", err, stdout.String())
	}
	if len(failRes) != 1 || len(failRes[0].Guardrails) == 0 || failRes[0].Guardrails[0].Passed {
		t.Fatalf("expected failed guardrail in JSON result, got %+v", failRes)
	}

	// 2. up --dry-run --force plans without mutating.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"up", "localbox", "--config", cfgPath, "--dry-run", "--force", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("up --dry-run --force failed (%d): %s", code, stderr.String())
	}
	var dryRes []engine.ActionResult
	if err := json.Unmarshal(stdout.Bytes(), &dryRes); err != nil {
		t.Fatalf("unmarshal dry-run JSON: %v", err)
	}
	if len(dryRes) != 1 || !dryRes[0].DryRun || !dryRes[0].Forced || dryRes[0].Workloads[0].Action != "would-start" {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	pidFile := filepath.Join(homeDir, ".local", "state", "anton", "sleeper.pid")
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatalf("expected no PID file created during --dry-run, stat err=%v", err)
	}

	// 3. up --force starts the workload despite guardrail failure.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"up", "--config", cfgPath, "--force", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("up --force failed (%d): %s", code, stderr.String())
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Fatalf("expected PID file after up --force: %v", err)
	}

	// 4. drain --dry-run and off --dry-run do not mutate running workload.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"drain", "--config", cfgPath, "--dry-run", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("drain --dry-run failed (%d): %s", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"off", "--config", cfgPath, "--dry-run", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("off --dry-run failed (%d): %s", code, stderr.String())
	}

	// 5. Real off cleans up.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"off", "--config", cfgPath, "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("off failed (%d): %s", code, stderr.String())
	}
}

// TestCLIRealBinaryTier2Lifecycle builds the real `anton` binary and executes
// `list` against examples/cluster.example.yaml plus `up -> status -> drain -> off`
// against a temporary local `exec` cluster.yaml.
func TestCLIRealBinaryTier2Lifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell exec lifecycle requires sh/sleep")
	}

	tmpDir := t.TempDir()
	homeDir := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}

	binPath := filepath.Join(tmpDir, "anton")
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/anton failed: %v\n%s", err, string(out))
	}

	runBin := func(args ...string) (string, string, error) {
		cmd := exec.Command(binPath, args...)
		cmd.Env = append(os.Environ(), "HOME="+homeDir)
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		return outBuf.String(), errBuf.String(), err
	}

	// 1. Real binary list against examples/cluster.example.yaml --json.
	exampleCfg := filepath.Join("..", "..", "examples", "cluster.example.yaml")
	stdout, stderr, err := runBin("list", "--config", exampleCfg, "--json")
	if err != nil {
		t.Fatalf("anton list failed: %v\nstderr: %s", err, stderr)
	}
	var summaries []engine.NodeSummary
	if err := json.Unmarshal([]byte(stdout), &summaries); err != nil {
		t.Fatalf("unmarshal example list JSON: %v\nstdout: %s", err, stdout)
	}
	if len(summaries) != 3 {
		t.Fatalf("expected 3 nodes in example cluster, got %d", len(summaries))
	}

	// 2. Temporary local exec cluster.yaml lifecycle: up -> status -> drain -> off.
	cfgPath := filepath.Join(tmpDir, "cluster.yaml")
	cfgYAML := `version: 1
nodes:
  devbox:
    tags: [local, tier2]
    transport:
      type: local
    guardrails:
      min_free_disk_gib: 1
      min_free_ram_mib: 1
    supervisor:
      type: exec
    workloads:
      sleeper:
        type: exec
        command: ["sleep", "60"]
        drain_latch: "~/.local/state/anton/tier2-sleeper.drain"
`
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatalf("write cluster.yaml: %v", err)
	}

	t.Cleanup(func() {
		_, _, _ = runBin("off", "--config", cfgPath)
	})

	// up
	stdout, stderr, err = runBin("up", "--config", cfgPath, "--json", "devbox")
	if err != nil {
		t.Fatalf("anton up failed: %v\nstderr: %s\nstdout: %s", err, stderr, stdout)
	}
	var upRes []engine.ActionResult
	if err := json.Unmarshal([]byte(stdout), &upRes); err != nil {
		t.Fatalf("unmarshal up JSON: %v\n%s", err, stdout)
	}
	if len(upRes) != 1 || upRes[0].Operation != "up" || upRes[0].Workloads[0].Action != "started" {
		t.Fatalf("unexpected up result: %+v", upRes)
	}

	// status -> running
	stdout, stderr, err = runBin("status", "--config", cfgPath, "--json")
	if err != nil {
		t.Fatalf("anton status (running) failed: %v\nstderr: %s", err, stderr)
	}
	var statuses []engine.NodeStatus
	if err := json.Unmarshal([]byte(stdout), &statuses); err != nil {
		t.Fatalf("unmarshal status JSON: %v\n%s", err, stdout)
	}
	if len(statuses) != 1 || !statuses[0].Reachable || len(statuses[0].Workloads) != 1 ||
		statuses[0].Workloads[0].State != supervisor.StateRunning || statuses[0].Workloads[0].ActiveSlots != 1 {
		t.Fatalf("expected running workload status, got %+v", statuses)
	}

	// drain
	stdout, stderr, err = runBin("drain", "--config", cfgPath, "--json", "--tag", "tier2")
	if err != nil {
		t.Fatalf("anton drain failed: %v\nstderr: %s", err, stderr)
	}
	var drainRes []engine.ActionResult
	if err := json.Unmarshal([]byte(stdout), &drainRes); err != nil {
		t.Fatalf("unmarshal drain JSON: %v", err)
	}
	if len(drainRes) != 1 || drainRes[0].Workloads[0].Action != "drained" {
		t.Fatalf("unexpected drain result: %+v", drainRes)
	}

	// status -> draining
	stdout, stderr, err = runBin("status", "--config", cfgPath, "--json")
	if err != nil {
		t.Fatalf("anton status (draining) failed: %v\nstderr: %s", err, stderr)
	}
	statuses = nil
	if err := json.Unmarshal([]byte(stdout), &statuses); err != nil {
		t.Fatalf("unmarshal draining status JSON: %v", err)
	}
	if statuses[0].Workloads[0].State != supervisor.StateDraining || !statuses[0].Workloads[0].Draining {
		t.Fatalf("expected draining workload status, got %+v", statuses)
	}

	// off
	stdout, stderr, err = runBin("off", "--config", cfgPath, "--json")
	if err != nil {
		t.Fatalf("anton off failed: %v\nstderr: %s", err, stderr)
	}
	var offRes []engine.ActionResult
	if err := json.Unmarshal([]byte(stdout), &offRes); err != nil {
		t.Fatalf("unmarshal off JSON: %v", err)
	}
	if len(offRes) != 1 || offRes[0].Workloads[0].Action != "stopped" {
		t.Fatalf("unexpected off result: %+v", offRes)
	}

	// status -> stopped
	stdout, stderr, err = runBin("status", "--config", cfgPath, "--json")
	if err != nil {
		t.Fatalf("anton status (stopped) failed: %v\nstderr: %s", err, stderr)
	}
	statuses = nil
	if err := json.Unmarshal([]byte(stdout), &statuses); err != nil {
		t.Fatalf("unmarshal stopped status JSON: %v", err)
	}
	if statuses[0].Workloads[0].State != supervisor.StateStopped || statuses[0].Workloads[0].ActiveSlots != 0 {
		t.Fatalf("expected stopped workload status, got %+v", statuses)
	}

	// Failure-mode checks on real binary: unknown node, empty tag match -> non-zero exit code.
	if _, _, err := runBin("status", "--config", cfgPath, "no-such-node"); err == nil {
		t.Fatal("expected non-zero exit code for unknown node")
	}
	if _, _, err := runBin("list", "--config", cfgPath, "--tag", "no-such-tag"); err == nil {
		t.Fatal("expected non-zero exit code for empty tag match")
	}
}
