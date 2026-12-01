package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jpsoftwareassociates/anton/internal/config"
	"github.com/jpsoftwareassociates/anton/internal/engine"
	"github.com/jpsoftwareassociates/anton/internal/guardrail"
	"github.com/jpsoftwareassociates/anton/internal/power"
	"github.com/jpsoftwareassociates/anton/internal/supervisor"
	"github.com/jpsoftwareassociates/anton/internal/transport"
	"github.com/jpsoftwareassociates/anton/internal/workload"
)

type fakeTransport struct {
	kind     string
	probeErr error
	onProbe  func() error
	execFn   func(ctx context.Context, cmd transport.Command) (transport.Result, error)
	cmds     []transport.Command
}

func (f *fakeTransport) Type() string { return f.kind }

func (f *fakeTransport) Probe(_ context.Context) error {
	if f.onProbe != nil {
		return f.onProbe()
	}
	return f.probeErr
}

func (f *fakeTransport) Exec(ctx context.Context, cmd transport.Command) (transport.Result, error) {
	f.cmds = append(f.cmds, cmd)
	if f.execFn != nil {
		return f.execFn(ctx, cmd)
	}
	return transport.Result{}, nil
}

type fakePowerDriver struct {
	kind         string
	wakeCalls    []power.Target
	waitCalls    []power.Target
	wakeErr      error
	waitReadyErr error
	onWake       func(target power.Target)
}

func (f *fakePowerDriver) Type() string { return f.kind }

func (f *fakePowerDriver) Wake(_ context.Context, target power.Target) error {
	f.wakeCalls = append(f.wakeCalls, target)
	if f.onWake != nil {
		f.onWake(target)
	}
	return f.wakeErr
}

func (f *fakePowerDriver) WaitReady(ctx context.Context, target power.Target, probe power.ProbeFunc) error {
	f.waitCalls = append(f.waitCalls, target)
	if f.waitReadyErr != nil {
		return f.waitReadyErr
	}
	if probe != nil {
		return probe(ctx)
	}
	return nil
}

type fakeWorkload struct {
	kind       string
	ops        []string
	lastSup    supervisor.Supervisor
	lastInst   workload.Instance
	statusResp supervisor.Status
	err        error
}

func (f *fakeWorkload) Type() string { return f.kind }

func (f *fakeWorkload) Up(_ context.Context, _ transport.Transport, sup supervisor.Supervisor, inst workload.Instance) error {
	f.ops = append(f.ops, "up:"+inst.ID)
	f.lastSup = sup
	f.lastInst = inst
	return f.err
}

func (f *fakeWorkload) Drain(_ context.Context, _ transport.Transport, sup supervisor.Supervisor, inst workload.Instance) error {
	f.ops = append(f.ops, "drain:"+inst.ID)
	f.lastSup = sup
	f.lastInst = inst
	return f.err
}

func (f *fakeWorkload) Off(_ context.Context, _ transport.Transport, sup supervisor.Supervisor, inst workload.Instance) error {
	f.ops = append(f.ops, "off:"+inst.ID)
	f.lastSup = sup
	f.lastInst = inst
	return f.err
}

func (f *fakeWorkload) Status(_ context.Context, _ transport.Transport, sup supervisor.Supervisor, inst workload.Instance) (supervisor.Status, error) {
	f.ops = append(f.ops, "status:"+inst.ID)
	f.lastSup = sup
	f.lastInst = inst
	return f.statusResp, f.err
}

type stubGuardrail struct {
	name string
	eval guardrail.Evaluation
	err  error
}

func (g stubGuardrail) Name() string { return g.name }

func (g stubGuardrail) Evaluate(_ context.Context, _ transport.Transport, _ guardrail.Requirement) (guardrail.Evaluation, error) {
	return g.eval, g.err
}

func sampleClusterConfig() config.ClusterConfig {
	return config.ClusterConfig{
		Version: 1,
		Nodes: map[string]config.NodeConfig{
			"anchor": {
				Tags:      []string{"linux", "always-on", "lan-relay"},
				Transport: config.TransportConfig{Type: "cloudflared-ssh", Host: "anchor.example.com", User: "ops"},
				Supervisor: &config.SupervisorConfig{
					Type: "systemd-user",
				},
			},
			"workstation": {
				Tags:      []string{"wsl2", "gpu"},
				Transport: config.TransportConfig{Type: "ssh", Target: "ops@workstation"},
				Power: &config.PowerConfig{
					Driver:      "wol",
					MAC:         "00:11:22:33:44:55",
					Broadcast:   "192.168.1.255",
					Port:        9,
					RelayNode:   "anchor",
					WakeTimeout: "5s",
				},
				Guardrails: &config.GuardrailConfig{
					MinFreeDiskGiB: 10,
					MinFreeRAMMiB:  2048,
				},
				Supervisor: &config.SupervisorConfig{
					Type: "systemd-user",
				},
				Workloads: map[string]config.WorkloadConfig{
					"worker": {
						Type:       "service",
						Unit:       "worker@.service",
						Slots:      3,
						DrainLatch: "~/.local/state/anton/worker.drain",
					},
				},
			},
			"laptop": {
				Tags:      []string{"darwin_arm64", "burst"},
				Transport: config.TransportConfig{Type: "local"},
				Guardrails: &config.GuardrailConfig{
					MinFreeDiskGiB:  5,
					MinFreeSwapMiB:  512,
					RequiresACPower: true,
				},
				Supervisor: &config.SupervisorConfig{
					Type: "launchd",
				},
				Workloads: map[string]config.WorkloadConfig{
					"worker": {
						Type:       "exec",
						Command:    []string{"sleep", "60"},
						DrainLatch: "~/.local/state/anton/worker.drain",
					},
				},
			},
		},
	}
}

func TestNewWiringAndRelayResolver(t *testing.T) {
	t.Parallel()

	if _, err := engine.New(config.ClusterConfig{}); err == nil {
		t.Fatal("expected New to reject invalid ClusterConfig")
	}

	cfg := sampleClusterConfig()
	eng, err := engine.New(cfg)
	if err != nil {
		t.Fatalf("engine.New failed: %v", err)
	}

	for _, id := range []string{"anchor", "workstation", "laptop"} {
		if eng.Transports[id] == nil {
			t.Fatalf("missing transport for node %q", id)
		}
	}
	if eng.Transports["anchor"].Type() != transport.TypeCloudflaredSSH {
		t.Fatalf("anchor transport type = %q, want %q", eng.Transports["anchor"].Type(), transport.TypeCloudflaredSSH)
	}
	if eng.Transports["workstation"].Type() != transport.TypeSSH {
		t.Fatalf("workstation transport type = %q, want %q", eng.Transports["workstation"].Type(), transport.TypeSSH)
	}
	if eng.Transports["laptop"].Type() != transport.TypeLocal {
		t.Fatalf("laptop transport type = %q, want %q", eng.Transports["laptop"].Type(), transport.TypeLocal)
	}

	if eng.PowerDrivers["wol"] == nil {
		t.Fatal("expected wol power driver to be wired")
	}
	for _, supKind := range []string{supervisor.TypeSystemdUser, supervisor.TypeLaunchd, supervisor.TypeExec} {
		if eng.Supervisors[supKind] == nil {
			t.Fatalf("expected supervisor %q to be wired", supKind)
		}
	}
	for _, wlKind := range []string{workload.TypeService, workload.TypeExec} {
		if eng.Workloads[wlKind] == nil {
			t.Fatalf("expected workload %q to be wired", wlKind)
		}
	}
	if len(eng.Guardrails) != 3 {
		t.Fatalf("len(Guardrails) = %d, want 3", len(eng.Guardrails))
	}

	// Verify RelayResolver dynamically resolves eng.Transports[relay_node].
	relayTx := &fakeTransport{kind: transport.TypeCloudflaredSSH}
	eng.Transports["anchor"] = relayTx

	err = eng.PowerDrivers["wol"].Wake(context.Background(), power.Target{
		NodeID:    "workstation",
		MAC:       "00:11:22:33:44:55",
		Broadcast: "192.168.1.255",
		Port:      9,
		RelayNode: "anchor",
	})
	if err != nil {
		t.Fatalf("WoL relay wake failed: %v", err)
	}
	if len(relayTx.cmds) != 1 || relayTx.cmds[0].Program != "sh" {
		t.Fatalf("expected relay transport to execute WoL shell command, got %+v", relayTx.cmds)
	}
}

func TestListAndSelectOptions(t *testing.T) {
	t.Parallel()

	eng, err := engine.New(sampleClusterConfig())
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}

	all, err := eng.List(context.Background(), engine.SelectOptions{})
	if err != nil {
		t.Fatalf("List(all): %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("len(all) = %d, want 3", len(all))
	}
	gotNames := []string{all[0].Node, all[1].Node, all[2].Node}
	if !slices.Equal(gotNames, []string{"anchor", "laptop", "workstation"}) {
		t.Fatalf("sorted node order = %v, want [anchor laptop workstation]", gotNames)
	}
	if all[1].Workloads[0].Slots != 1 {
		t.Fatalf("default workload slots = %d, want 1", all[1].Workloads[0].Slots)
	}
	if all[2].Power != "wol" || all[2].RelayNode != "anchor" {
		t.Fatalf("unexpected workstation summary: %+v", all[2])
	}

	byTag, err := eng.List(context.Background(), engine.SelectOptions{Tag: "gpu"})
	if err != nil {
		t.Fatalf("List(tag=gpu): %v", err)
	}
	if len(byTag) != 1 || byTag[0].Node != "workstation" {
		t.Fatalf("List(tag=gpu) = %+v, want [workstation]", byTag)
	}

	byNode, err := eng.List(context.Background(), engine.SelectOptions{Nodes: []string{"laptop"}})
	if err != nil {
		t.Fatalf("List(nodes=[laptop]): %v", err)
	}
	if len(byNode) != 1 || byNode[0].Node != "laptop" {
		t.Fatalf("List(nodes=[laptop]) = %+v, want [laptop]", byNode)
	}

	if _, err := eng.List(context.Background(), engine.SelectOptions{Nodes: []string{"ghost"}}); err == nil {
		t.Fatal("expected error for unknown node")
	}
	if _, err := eng.List(context.Background(), engine.SelectOptions{Tag: "missing-tag"}); err == nil {
		t.Fatal("expected error for empty tag match")
	}
}

func TestStatusReachableAndUnreachable(t *testing.T) {
	t.Parallel()

	eng, err := engine.New(sampleClusterConfig())
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}

	anchorTx := &fakeTransport{kind: transport.TypeCloudflaredSSH, probeErr: errors.New("connection refused")}
	wsTx := &fakeTransport{kind: transport.TypeSSH, probeErr: nil}
	svcWl := &fakeWorkload{
		kind:       workload.TypeService,
		statusResp: supervisor.Status{State: supervisor.StateRunning, ActiveSlots: 3, Detail: "active"},
	}

	eng.Transports["anchor"] = anchorTx
	eng.Transports["workstation"] = wsTx
	eng.Workloads[workload.TypeService] = svcWl
	eng.Guardrails = []guardrail.Guardrail{
		stubGuardrail{name: "disk", eval: guardrail.Evaluation{Name: "disk", Passed: true, Detail: "42 GiB free"}},
	}

	statuses, err := eng.Status(context.Background(), engine.ActionOptions{
		SelectOptions: engine.SelectOptions{Nodes: []string{"anchor", "workstation"}},
	})
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if len(statuses) != 2 {
		t.Fatalf("len(statuses) = %d, want 2", len(statuses))
	}

	if statuses[0].Node != "anchor" || statuses[0].Reachable || !strings.Contains(statuses[0].ProbeError, "connection refused") {
		t.Fatalf("unexpected anchor status: %+v", statuses[0])
	}
	if len(anchorTx.cmds) != 0 {
		t.Fatalf("expected zero exec calls on unreachable node, got %d", len(anchorTx.cmds))
	}

	ws := statuses[1]
	if ws.Node != "workstation" || !ws.Reachable || len(ws.Guardrails) != 1 || !ws.Guardrails[0].Passed {
		t.Fatalf("unexpected workstation status: %+v", ws)
	}
	if len(ws.Workloads) != 1 || ws.Workloads[0].State != supervisor.StateRunning || ws.Workloads[0].ActiveSlots != 3 {
		t.Fatalf("unexpected workstation workload status: %+v", ws.Workloads)
	}
}

func TestWakeScenarios(t *testing.T) {
	t.Parallel()

	t.Run("skips wake when already reachable", func(t *testing.T) {
		eng, _ := engine.New(sampleClusterConfig())
		pwr := &fakePowerDriver{kind: "wol"}
		eng.Transports["workstation"] = &fakeTransport{kind: transport.TypeSSH}
		eng.PowerDrivers["wol"] = pwr

		res, err := eng.Wake(context.Background(), engine.ActionOptions{
			SelectOptions: engine.SelectOptions{Nodes: []string{"workstation"}},
		})
		if err != nil {
			t.Fatalf("Wake failed: %v", err)
		}
		if len(res) != 1 || res[0].Action != "already-reachable" || !res[0].Reachable {
			t.Fatalf("unexpected WakeResult: %+v", res)
		}
		if len(pwr.wakeCalls) != 0 || len(pwr.waitCalls) != 0 {
			t.Fatalf("expected no WoL calls when already reachable, got wake=%d wait=%d", len(pwr.wakeCalls), len(pwr.waitCalls))
		}
	})

	t.Run("dry-run plans wake without mutating", func(t *testing.T) {
		eng, _ := engine.New(sampleClusterConfig())
		pwr := &fakePowerDriver{kind: "wol"}
		eng.Transports["workstation"] = &fakeTransport{kind: transport.TypeSSH, probeErr: errors.New("asleep")}
		eng.PowerDrivers["wol"] = pwr

		res, err := eng.Wake(context.Background(), engine.ActionOptions{
			SelectOptions: engine.SelectOptions{Nodes: []string{"workstation"}},
			DryRun:        true,
		})
		if err != nil {
			t.Fatalf("Wake dry-run failed: %v", err)
		}
		if len(res) != 1 || res[0].Action != "would-wake" || !res[0].DryRun || res[0].RelayNode != "anchor" {
			t.Fatalf("unexpected dry-run WakeResult: %+v", res)
		}
		if len(pwr.wakeCalls) != 0 || len(pwr.waitCalls) != 0 {
			t.Fatalf("expected zero Wake/WaitReady calls in dry-run")
		}
	})

	t.Run("wakes sleeping node and waits for readiness", func(t *testing.T) {
		eng, _ := engine.New(sampleClusterConfig())
		awake := false
		eng.Transports["workstation"] = &fakeTransport{
			kind: transport.TypeSSH,
			onProbe: func() error {
				if !awake {
					return errors.New("asleep")
				}
				return nil
			},
		}
		pwr := &fakePowerDriver{
			kind:   "wol",
			onWake: func(_ power.Target) { awake = true },
		}
		eng.PowerDrivers["wol"] = pwr

		res, err := eng.Wake(context.Background(), engine.ActionOptions{
			SelectOptions: engine.SelectOptions{Nodes: []string{"workstation"}},
		})
		if err != nil {
			t.Fatalf("Wake failed: %v", err)
		}
		if len(res) != 1 || res[0].Action != "woken" || !res[0].Reachable {
			t.Fatalf("unexpected WakeResult: %+v", res)
		}
		if len(pwr.wakeCalls) != 1 || len(pwr.waitCalls) != 1 || pwr.wakeCalls[0].WakeTimeout != 5*time.Second {
			t.Fatalf("unexpected power driver calls: wake=%+v wait=%+v", pwr.wakeCalls, pwr.waitCalls)
		}
	})

	t.Run("unreachable node without power driver errors", func(t *testing.T) {
		eng, _ := engine.New(sampleClusterConfig())
		eng.Transports["anchor"] = &fakeTransport{kind: transport.TypeCloudflaredSSH, probeErr: errors.New("offline")}

		if _, err := eng.Wake(context.Background(), engine.ActionOptions{
			SelectOptions: engine.SelectOptions{Nodes: []string{"anchor"}},
		}); err == nil {
			t.Fatal("expected error waking unreachable node with no power config")
		}
	})
}

func TestUpGuardrailsForceAndDryRun(t *testing.T) {
	t.Parallel()

	t.Run("blocks on failed guardrail without force", func(t *testing.T) {
		eng, _ := engine.New(sampleClusterConfig())
		eng.Transports["laptop"] = &fakeTransport{kind: transport.TypeLocal}
		execWl := &fakeWorkload{kind: workload.TypeExec}
		eng.Workloads[workload.TypeExec] = execWl
		eng.Guardrails = []guardrail.Guardrail{
			stubGuardrail{name: "disk", eval: guardrail.Evaluation{Name: "disk", Passed: false, Detail: "2 GiB free (< 5 GiB required)"}},
		}

		results, err := eng.Up(context.Background(), engine.ActionOptions{
			SelectOptions: engine.SelectOptions{Nodes: []string{"laptop"}},
		})
		if err == nil || !strings.Contains(err.Error(), "guardrail") || !strings.Contains(err.Error(), "--force") {
			t.Fatalf("expected guardrail failure error mentioning --force, got %v", err)
		}
		if len(execWl.ops) != 0 {
			t.Fatalf("expected workload not to start when guardrail fails, got %v", execWl.ops)
		}
		if len(results) != 1 || len(results[0].Guardrails) != 1 || results[0].Guardrails[0].Passed {
			t.Fatalf("expected recorded failed guardrail evaluation in ActionResult, got %+v", results)
		}
	})

	t.Run("force overrides guardrail check and starts exec workload with exec supervisor", func(t *testing.T) {
		eng, _ := engine.New(sampleClusterConfig())
		eng.Transports["laptop"] = &fakeTransport{kind: transport.TypeLocal}
		execWl := &fakeWorkload{kind: workload.TypeExec}
		eng.Workloads[workload.TypeExec] = execWl
		eng.Guardrails = []guardrail.Guardrail{
			stubGuardrail{name: "disk", eval: guardrail.Evaluation{Name: "disk", Passed: false, Detail: "low disk"}},
		}

		results, err := eng.Up(context.Background(), engine.ActionOptions{
			SelectOptions: engine.SelectOptions{Nodes: []string{"laptop"}},
			Force:         true,
		})
		if err != nil {
			t.Fatalf("Up with --force failed: %v", err)
		}
		if len(results) != 1 || !results[0].Forced || len(results[0].Workloads) != 1 || results[0].Workloads[0].Action != "started" {
			t.Fatalf("unexpected Up --force result: %+v", results)
		}
		if !slices.Equal(execWl.ops, []string{"up:worker"}) {
			t.Fatalf("workload ops = %v, want [up:worker]", execWl.ops)
		}
		if execWl.lastSup == nil || execWl.lastSup.Type() != supervisor.TypeExec {
			t.Fatalf("expected exec workload to resolve %q supervisor, got %v", supervisor.TypeExec, execWl.lastSup)
		}
	})

	t.Run("dry-run on sleeping node plans wake and workload start without mutating", func(t *testing.T) {
		eng, _ := engine.New(sampleClusterConfig())
		eng.Transports["workstation"] = &fakeTransport{kind: transport.TypeSSH, probeErr: errors.New("asleep")}
		pwr := &fakePowerDriver{kind: "wol"}
		svcWl := &fakeWorkload{kind: workload.TypeService}
		eng.PowerDrivers["wol"] = pwr
		eng.Workloads[workload.TypeService] = svcWl

		results, err := eng.Up(context.Background(), engine.ActionOptions{
			SelectOptions: engine.SelectOptions{Nodes: []string{"workstation"}},
			DryRun:        true,
		})
		if err != nil {
			t.Fatalf("Up --dry-run failed: %v", err)
		}
		if len(pwr.wakeCalls) != 0 || len(svcWl.ops) != 0 {
			t.Fatalf("expected zero mutations in dry-run, got wake=%d ops=%v", len(pwr.wakeCalls), svcWl.ops)
		}
		if len(results) != 1 || results[0].Wake == nil || results[0].Wake.Action != "would-wake" ||
			len(results[0].Workloads) != 1 || results[0].Workloads[0].Action != "would-start" {
			t.Fatalf("unexpected dry-run ActionResult: %+v", results)
		}
	})

	t.Run("wakes sleeping node then checks guardrails then starts service workload", func(t *testing.T) {
		eng, _ := engine.New(sampleClusterConfig())
		awake := false
		eng.Transports["workstation"] = &fakeTransport{
			kind: transport.TypeSSH,
			onProbe: func() error {
				if !awake {
					return errors.New("asleep")
				}
				return nil
			},
		}
		eng.PowerDrivers["wol"] = &fakePowerDriver{
			kind:   "wol",
			onWake: func(_ power.Target) { awake = true },
		}
		eng.Guardrails = []guardrail.Guardrail{
			stubGuardrail{name: "disk", eval: guardrail.Evaluation{Name: "disk", Passed: true, Detail: "50 GiB free"}},
		}
		svcWl := &fakeWorkload{kind: workload.TypeService}
		eng.Workloads[workload.TypeService] = svcWl

		results, err := eng.Up(context.Background(), engine.ActionOptions{
			SelectOptions: engine.SelectOptions{Nodes: []string{"workstation"}},
		})
		if err != nil {
			t.Fatalf("Up failed: %v", err)
		}
		if len(results) != 1 || results[0].Wake == nil || results[0].Wake.Action != "woken" ||
			len(results[0].Workloads) != 1 || results[0].Workloads[0].Action != "started" {
			t.Fatalf("unexpected Up result: %+v", results)
		}
		if svcWl.lastSup == nil || svcWl.lastSup.Type() != supervisor.TypeSystemdUser {
			t.Fatalf("expected service workload to resolve %q supervisor, got %v", supervisor.TypeSystemdUser, svcWl.lastSup)
		}
	})
}

func TestDrainAndOffLifecycleAndDryRun(t *testing.T) {
	t.Parallel()

	eng, _ := engine.New(sampleClusterConfig())
	eng.Transports["laptop"] = &fakeTransport{kind: transport.TypeLocal}
	eng.Transports["anchor"] = &fakeTransport{kind: transport.TypeCloudflaredSSH}
	execWl := &fakeWorkload{kind: workload.TypeExec}
	eng.Workloads[workload.TypeExec] = execWl

	dryDrain, err := eng.Drain(context.Background(), engine.ActionOptions{
		SelectOptions: engine.SelectOptions{Nodes: []string{"laptop"}},
		DryRun:        true,
	})
	if err != nil {
		t.Fatalf("Drain --dry-run failed: %v", err)
	}
	if len(dryDrain) != 1 || dryDrain[0].Workloads[0].Action != "would-drain" || len(execWl.ops) != 0 {
		t.Fatalf("unexpected Drain --dry-run result: %+v ops=%v", dryDrain, execWl.ops)
	}

	drained, err := eng.Drain(context.Background(), engine.ActionOptions{
		SelectOptions: engine.SelectOptions{Nodes: []string{"anchor", "laptop"}},
	})
	if err != nil {
		t.Fatalf("Drain failed: %v", err)
	}
	if !drained[0].Skipped || drained[1].Workloads[0].Action != "drained" {
		t.Fatalf("unexpected Drain results: %+v", drained)
	}

	dryOff, err := eng.Off(context.Background(), engine.ActionOptions{
		SelectOptions: engine.SelectOptions{Nodes: []string{"laptop"}},
		DryRun:        true,
	})
	if err != nil {
		t.Fatalf("Off --dry-run failed: %v", err)
	}
	if dryOff[0].Workloads[0].Action != "would-stop" {
		t.Fatalf("unexpected Off --dry-run result: %+v", dryOff)
	}

	stopped, err := eng.Off(context.Background(), engine.ActionOptions{
		SelectOptions: engine.SelectOptions{Nodes: []string{"laptop"}},
	})
	if err != nil {
		t.Fatalf("Off failed: %v", err)
	}
	if stopped[0].Workloads[0].Action != "stopped" {
		t.Fatalf("unexpected Off result: %+v", stopped)
	}
	if !slices.Equal(execWl.ops, []string{"drain:worker", "off:worker"}) {
		t.Fatalf("ops = %v, want [drain:worker off:worker]", execWl.ops)
	}

	eng.Transports["laptop"] = &fakeTransport{kind: transport.TypeLocal, probeErr: errors.New("unreachable")}
	if _, err := eng.Off(context.Background(), engine.ActionOptions{
		SelectOptions: engine.SelectOptions{Nodes: []string{"laptop"}},
	}); err == nil {
		t.Fatal("expected error running Off on unreachable node")
	}
}

func TestJSONSchemaFields(t *testing.T) {
	t.Parallel()

	eng, _ := engine.New(sampleClusterConfig())
	eng.Transports["workstation"] = &fakeTransport{kind: transport.TypeSSH}
	eng.Guardrails = []guardrail.Guardrail{
		stubGuardrail{name: "disk", eval: guardrail.Evaluation{Name: "disk", Passed: true, Detail: "ok"}},
	}
	eng.Workloads[workload.TypeService] = &fakeWorkload{
		kind:       workload.TypeService,
		statusResp: supervisor.Status{State: supervisor.StateDraining, ActiveSlots: 2, Draining: true},
	}

	statuses, err := eng.Status(context.Background(), engine.ActionOptions{
		SelectOptions: engine.SelectOptions{Nodes: []string{"workstation"}},
	})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	raw, err := json.Marshal(statuses)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	item := decoded[0]
	for _, key := range []string{"node", "tags", "transport", "reachable", "guardrails", "workloads"} {
		if _, ok := item[key]; !ok {
			t.Fatalf("missing expected snake_case JSON key %q in %s", key, string(raw))
		}
	}
}
