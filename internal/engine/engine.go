// Package engine wires the core cluster orchestrator interfaces together
// into a stateless control-plane engine suitable for both CLI and future daemon modes.
package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jpsoftwareassociates/anton/internal/config"
	"github.com/jpsoftwareassociates/anton/internal/guardrail"
	"github.com/jpsoftwareassociates/anton/internal/power"
	"github.com/jpsoftwareassociates/anton/internal/supervisor"
	"github.com/jpsoftwareassociates/anton/internal/transport"
	"github.com/jpsoftwareassociates/anton/internal/workload"
)

// DefaultWakeTimeout is used when a node enables Wake-on-LAN without an explicit wake_timeout.
const DefaultWakeTimeout = 90 * time.Second

// Engine orchestrates lazy cluster operations across configured nodes using
// pluggable transport, power, guardrail, supervisor, and workload drivers.
type Engine struct {
	Config       config.ClusterConfig
	Transports   map[string]transport.Transport
	PowerDrivers map[string]power.PowerDriver
	Supervisors  map[string]supervisor.Supervisor
	Workloads    map[string]workload.Workload
	Guardrails   []guardrail.Guardrail
}

// SelectOptions filters target nodes by explicit IDs and/or tag.
type SelectOptions struct {
	Nodes []string
	Tag   string
}

// ActionOptions configures node selection and execution flags for engine operations.
type ActionOptions struct {
	SelectOptions
	DryRun bool
	Force  bool
}

// WorkloadSummary describes a workload configured on a node.
type WorkloadSummary struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Unit  string `json:"unit,omitempty"`
	Slots int    `json:"slots"`
}

// NodeSummary describes a node's static inventory metadata.
type NodeSummary struct {
	Node       string            `json:"node"`
	Tags       []string          `json:"tags,omitempty"`
	Transport  string            `json:"transport"`
	Power      string            `json:"power,omitempty"`
	RelayNode  string            `json:"relay_node,omitempty"`
	Supervisor string            `json:"supervisor,omitempty"`
	Workloads  []WorkloadSummary `json:"workloads,omitempty"`
}

// GuardrailResult reports the outcome of a single host guardrail check.
type GuardrailResult struct {
	Name    string `json:"name"`
	Passed  bool   `json:"passed"`
	Detail  string `json:"detail,omitempty"`
	Skipped bool   `json:"skipped,omitempty"`
}

// WorkloadStatus captures the live observed state of a node workload.
type WorkloadStatus struct {
	ID          string           `json:"id"`
	Type        string           `json:"type"`
	State       supervisor.State `json:"state"`
	ActiveSlots int              `json:"active_slots"`
	Draining    bool             `json:"draining"`
	Detail      string           `json:"detail,omitempty"`
	Error       string           `json:"error,omitempty"`
}

// NodeStatus captures live reachability, guardrail evaluations, and workload state for a node.
type NodeStatus struct {
	Node       string            `json:"node"`
	Tags       []string          `json:"tags,omitempty"`
	Transport  string            `json:"transport"`
	Reachable  bool              `json:"reachable"`
	ProbeError string            `json:"probe_error,omitempty"`
	Guardrails []GuardrailResult `json:"guardrails,omitempty"`
	Workloads  []WorkloadStatus  `json:"workloads,omitempty"`
	Error      string            `json:"error,omitempty"`
}

// WakeResult reports the outcome of a wake operation on a node.
type WakeResult struct {
	Node      string `json:"node"`
	Action    string `json:"action"`
	Reachable bool   `json:"reachable"`
	DryRun    bool   `json:"dry_run,omitempty"`
	RelayNode string `json:"relay_node,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// WorkloadActionResult reports the outcome of a lifecycle action on a single workload.
type WorkloadActionResult struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Action string `json:"action"`
	Detail string `json:"detail,omitempty"`
}

// ActionResult reports the outcome of an up, drain, or off operation on a node.
type ActionResult struct {
	Node       string                 `json:"node"`
	Operation  string                 `json:"operation"`
	DryRun     bool                   `json:"dry_run,omitempty"`
	Forced     bool                   `json:"forced,omitempty"`
	Wake       *WakeResult            `json:"wake,omitempty"`
	Guardrails []GuardrailResult      `json:"guardrails,omitempty"`
	Workloads  []WorkloadActionResult `json:"workloads,omitempty"`
	Skipped    bool                   `json:"skipped,omitempty"`
	Detail     string                 `json:"detail,omitempty"`
}

// New validates cfg and wires all per-node transports, power drivers (including WoL
// RelayResolver), OS supervisors, built-in workloads, and default guardrails.
func New(cfg config.ClusterConfig) (*Engine, error) {
	if err := config.Validate(cfg); err != nil {
		return nil, err
	}

	eng := &Engine{
		Config:       cfg,
		Transports:   make(map[string]transport.Transport, len(cfg.Nodes)),
		PowerDrivers: make(map[string]power.PowerDriver, 1),
		Supervisors:  make(map[string]supervisor.Supervisor, 3),
		Workloads:    make(map[string]workload.Workload, 2),
		Guardrails:   guardrail.DefaultGuardrails(),
	}

	nodeIDs := sortedNodeIDs(cfg.Nodes)
	for _, nodeID := range nodeIDs {
		node := cfg.Nodes[nodeID]
		tx, err := transport.New(transport.Options{
			Type:   node.Transport.Type,
			Target: node.Transport.Target,
			Host:   node.Transport.Host,
			User:   node.Transport.User,
		})
		if err != nil {
			return nil, fmt.Errorf("node %q transport: %w", nodeID, err)
		}
		eng.Transports[nodeID] = tx
	}

	eng.PowerDrivers["wol"] = power.NewWoLDriver(power.WoLOptions{
		RelayResolver: func(relayNodeID string) (transport.Transport, error) {
			tx, ok := eng.Transports[relayNodeID]
			if !ok || tx == nil {
				return nil, fmt.Errorf("unknown relay node %q", relayNodeID)
			}
			return tx, nil
		},
	})

	for _, kind := range []string{supervisor.TypeSystemdUser, supervisor.TypeLaunchd, supervisor.TypeExec} {
		sup, err := supervisor.New(kind)
		if err != nil {
			return nil, err
		}
		eng.Supervisors[kind] = sup
	}

	for _, kind := range []string{workload.TypeService, workload.TypeExec} {
		wl, err := workload.New(kind)
		if err != nil {
			return nil, err
		}
		eng.Workloads[kind] = wl
	}

	return eng, nil
}

// List returns deterministic inventory summaries for nodes matching opts.
func (e *Engine) List(ctx context.Context, opts SelectOptions) ([]NodeSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	nodeIDs, err := config.SelectNodes(e.Config, opts.Nodes, opts.Tag)
	if err != nil {
		return nil, err
	}

	summaries := make([]NodeSummary, 0, len(nodeIDs))
	for _, nodeID := range nodeIDs {
		node := e.Config.Nodes[nodeID]
		summary := NodeSummary{
			Node:      nodeID,
			Tags:      slices.Clone(node.Tags),
			Transport: node.Transport.Type,
		}
		if node.Power != nil {
			summary.Power = node.Power.Driver
			summary.RelayNode = node.Power.RelayNode
		}
		if node.Supervisor != nil {
			summary.Supervisor = node.Supervisor.Type
		}
		for _, wID := range sortedWorkloadIDs(node.Workloads) {
			wCfg := node.Workloads[wID]
			slots := wCfg.Slots
			if slots == 0 {
				slots = 1
			}
			summary.Workloads = append(summary.Workloads, WorkloadSummary{
				ID:    wID,
				Type:  wCfg.Type,
				Unit:  wCfg.Unit,
				Slots: slots,
			})
		}
		summaries = append(summaries, summary)
	}
	return summaries, nil
}

// Status probes live transport reachability, host guardrails, and workload states
// across all selected nodes. Sleeping/unreachable nodes are reported with Reachable=false.
func (e *Engine) Status(ctx context.Context, opts ActionOptions) ([]NodeStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	nodeIDs, err := config.SelectNodes(e.Config, opts.Nodes, opts.Tag)
	if err != nil {
		return nil, err
	}

	statuses := make([]NodeStatus, 0, len(nodeIDs))
	var errs []error

	for _, nodeID := range nodeIDs {
		node := e.Config.Nodes[nodeID]
		st := NodeStatus{
			Node:      nodeID,
			Tags:      slices.Clone(node.Tags),
			Transport: node.Transport.Type,
		}

		tx, err := e.resolveTransport(nodeID)
		if err != nil {
			st.Error = err.Error()
			statuses = append(statuses, st)
			errs = append(errs, err)
			continue
		}

		if probeErr := tx.Probe(ctx); probeErr != nil {
			st.Reachable = false
			st.ProbeError = probeErr.Error()
			statuses = append(statuses, st)
			if ctxErr := ctx.Err(); ctxErr != nil {
				errs = append(errs, ctxErr)
				break
			}
			continue
		}
		st.Reachable = true

		var nodeErrs []error
		if node.Guardrails != nil && len(e.Guardrails) > 0 {
			evals, evalErr := guardrail.EvaluateAll(ctx, tx, guardrailRequirement(node.Guardrails), e.Guardrails)
			st.Guardrails = toGuardrailResults(evals)
			if evalErr != nil {
				nodeErrs = append(nodeErrs, fmt.Errorf("node %q guardrails: %w", nodeID, evalErr))
			}
		}

		for _, wID := range sortedWorkloadIDs(node.Workloads) {
			wCfg := node.Workloads[wID]
			ws := WorkloadStatus{
				ID:    wID,
				Type:  wCfg.Type,
				State: supervisor.StateUnknown,
			}

			wl, sup, resolveErr := e.resolveWorkloadAndSupervisor(nodeID, node, wID, wCfg)
			if resolveErr != nil {
				ws.Error = resolveErr.Error()
				st.Workloads = append(st.Workloads, ws)
				nodeErrs = append(nodeErrs, resolveErr)
				continue
			}

			inst := workloadInstance(wID, wCfg)
			supStatus, statusErr := wl.Status(ctx, tx, sup, inst)
			ws.State = supStatus.State
			ws.ActiveSlots = supStatus.ActiveSlots
			ws.Draining = supStatus.Draining
			ws.Detail = supStatus.Detail
			if statusErr != nil {
				ws.Error = statusErr.Error()
				nodeErrs = append(nodeErrs, fmt.Errorf("node %q workload %q: %w", nodeID, wID, statusErr))
			}
			st.Workloads = append(st.Workloads, ws)
		}

		if len(nodeErrs) > 0 {
			joined := errors.Join(nodeErrs...)
			st.Error = joined.Error()
			errs = append(errs, joined)
		}
		statuses = append(statuses, st)
	}

	return statuses, errors.Join(errs...)
}

// Wake ensures each selected node is reachable, skipping nodes that already respond
// to Probe or dispatching power wake + WaitReady (unless DryRun is true).
func (e *Engine) Wake(ctx context.Context, opts ActionOptions) ([]WakeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	nodeIDs, err := config.SelectNodes(e.Config, opts.Nodes, opts.Tag)
	if err != nil {
		return nil, err
	}

	results := make([]WakeResult, 0, len(nodeIDs))
	var errs []error

	for _, nodeID := range nodeIDs {
		res, wakeErr := e.wakeNode(ctx, nodeID, e.Config.Nodes[nodeID], opts.DryRun)
		results = append(results, res)
		if wakeErr != nil {
			errs = append(errs, wakeErr)
			if ctx.Err() != nil {
				break
			}
		}
	}

	return results, errors.Join(errs...)
}

// Up wakes sleeping nodes if needed, evaluates host guardrails (unless Force is true),
// and starts configured workloads (or plans without mutating when DryRun is true).
func (e *Engine) Up(ctx context.Context, opts ActionOptions) ([]ActionResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	nodeIDs, err := config.SelectNodes(e.Config, opts.Nodes, opts.Tag)
	if err != nil {
		return nil, err
	}

	results := make([]ActionResult, 0, len(nodeIDs))
	var errs []error

	for _, nodeID := range nodeIDs {
		res, upErr := e.upNode(ctx, nodeID, e.Config.Nodes[nodeID], opts)
		results = append(results, res)
		if upErr != nil {
			errs = append(errs, upErr)
			if ctx.Err() != nil {
				break
			}
		}
	}

	return results, errors.Join(errs...)
}

// Drain gracefully drains configured workloads across selected nodes.
func (e *Engine) Drain(ctx context.Context, opts ActionOptions) ([]ActionResult, error) {
	return e.runWorkloadLifecycle(ctx, "drain", opts)
}

// Off cleanly stops configured workloads across selected nodes.
func (e *Engine) Off(ctx context.Context, opts ActionOptions) ([]ActionResult, error) {
	return e.runWorkloadLifecycle(ctx, "off", opts)
}

func (e *Engine) runWorkloadLifecycle(ctx context.Context, op string, opts ActionOptions) ([]ActionResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	nodeIDs, err := config.SelectNodes(e.Config, opts.Nodes, opts.Tag)
	if err != nil {
		return nil, err
	}

	results := make([]ActionResult, 0, len(nodeIDs))
	var errs []error

	for _, nodeID := range nodeIDs {
		node := e.Config.Nodes[nodeID]
		res := ActionResult{
			Node:      nodeID,
			Operation: op,
			DryRun:    opts.DryRun,
		}

		wIDs := sortedWorkloadIDs(node.Workloads)
		if len(wIDs) == 0 {
			res.Skipped = true
			res.Detail = "no workloads configured"
			results = append(results, res)
			continue
		}

		tx, txErr := e.resolveTransport(nodeID)
		if txErr != nil {
			res.Detail = txErr.Error()
			results = append(results, res)
			errs = append(errs, txErr)
			continue
		}

		if !opts.DryRun {
			if probeErr := tx.Probe(ctx); probeErr != nil {
				wrapped := fmt.Errorf("%s node %q: node is unreachable: %w", op, nodeID, probeErr)
				res.Detail = wrapped.Error()
				results = append(results, res)
				errs = append(errs, wrapped)
				if ctx.Err() != nil {
					break
				}
				continue
			}
		}

		var nodeErr error
		for _, wID := range wIDs {
			wCfg := node.Workloads[wID]
			wl, sup, resolveErr := e.resolveWorkloadAndSupervisor(nodeID, node, wID, wCfg)
			if resolveErr != nil {
				nodeErr = resolveErr
				break
			}

			if opts.DryRun {
				action := "would-stop"
				verb := "stop"
				if op == "drain" {
					action = "would-drain"
					verb = "drain"
				}
				res.Workloads = append(res.Workloads, WorkloadActionResult{
					ID:     wID,
					Type:   wCfg.Type,
					Action: action,
					Detail: fmt.Sprintf("would %s via %s supervisor", verb, sup.Type()),
				})
				continue
			}

			inst := workloadInstance(wID, wCfg)
			var action string
			var execErr error
			if op == "drain" {
				action = "drained"
				execErr = wl.Drain(ctx, tx, sup, inst)
			} else {
				action = "stopped"
				execErr = wl.Off(ctx, tx, sup, inst)
			}
			if execErr != nil {
				nodeErr = fmt.Errorf("%s node %q workload %q: %w", op, nodeID, wID, execErr)
				break
			}
			res.Workloads = append(res.Workloads, WorkloadActionResult{
				ID:     wID,
				Type:   wCfg.Type,
				Action: action,
				Detail: fmt.Sprintf("%s via %s supervisor", action, sup.Type()),
			})
		}

		if nodeErr != nil {
			res.Detail = nodeErr.Error()
			errs = append(errs, nodeErr)
		}
		results = append(results, res)
	}

	return results, errors.Join(errs...)
}

func (e *Engine) wakeNode(ctx context.Context, nodeID string, node config.NodeConfig, dryRun bool) (WakeResult, error) {
	tx, err := e.resolveTransport(nodeID)
	if err != nil {
		return WakeResult{Node: nodeID, Action: "error", Detail: err.Error()}, err
	}

	if probeErr := tx.Probe(ctx); probeErr == nil {
		return WakeResult{
			Node:      nodeID,
			Action:    "already-reachable",
			Reachable: true,
			DryRun:    dryRun,
			Detail:    "node is already reachable",
		}, nil
	} else if ctxErr := ctx.Err(); ctxErr != nil {
		return WakeResult{
			Node:   nodeID,
			Action: "error",
			DryRun: dryRun,
			Detail: ctxErr.Error(),
		}, ctxErr
	}

	if node.Power == nil {
		err := fmt.Errorf("wake node %q: node is unreachable and has no power driver configured", nodeID)
		return WakeResult{
			Node:   nodeID,
			Action: "unreachable",
			DryRun: dryRun,
			Detail: err.Error(),
		}, err
	}

	drv, ok := e.PowerDrivers[node.Power.Driver]
	if !ok || drv == nil {
		err := fmt.Errorf("wake node %q: power driver %q is not configured", nodeID, node.Power.Driver)
		return WakeResult{
			Node:   nodeID,
			Action: "error",
			DryRun: dryRun,
			Detail: err.Error(),
		}, err
	}

	target, err := powerTarget(nodeID, node.Power)
	if err != nil {
		return WakeResult{
			Node:   nodeID,
			Action: "error",
			DryRun: dryRun,
			Detail: err.Error(),
		}, err
	}

	if target.RelayNode != "" {
		if _, relayErr := e.resolveTransport(target.RelayNode); relayErr != nil {
			err := fmt.Errorf("wake node %q: relay_node %q transport is not configured: %w", nodeID, target.RelayNode, relayErr)
			return WakeResult{
				Node:      nodeID,
				Action:    "error",
				DryRun:    dryRun,
				RelayNode: target.RelayNode,
				Detail:    err.Error(),
			}, err
		}
	}

	if dryRun {
		bcast := target.Broadcast
		if bcast == "" {
			bcast = power.DefaultBroadcast
		}
		port := target.Port
		if port == 0 {
			port = power.DefaultPort
		}
		detail := fmt.Sprintf("would send %s packet for %s to %s:%d", drv.Type(), target.MAC, bcast, port)
		if target.RelayNode != "" {
			detail += fmt.Sprintf(" via relay %s", target.RelayNode)
		}
		return WakeResult{
			Node:      nodeID,
			Action:    "would-wake",
			Reachable: false,
			DryRun:    true,
			RelayNode: target.RelayNode,
			Detail:    detail,
		}, nil
	}

	if err := drv.Wake(ctx, target); err != nil {
		wrapped := fmt.Errorf("wake node %q: %w", nodeID, err)
		return WakeResult{
			Node:      nodeID,
			Action:    "error",
			RelayNode: target.RelayNode,
			Detail:    wrapped.Error(),
		}, wrapped
	}

	if err := drv.WaitReady(ctx, target, tx.Probe); err != nil {
		wrapped := fmt.Errorf("wake node %q: %w", nodeID, err)
		return WakeResult{
			Node:      nodeID,
			Action:    "timeout",
			RelayNode: target.RelayNode,
			Detail:    wrapped.Error(),
		}, wrapped
	}

	return WakeResult{
		Node:      nodeID,
		Action:    "woken",
		Reachable: true,
		RelayNode: target.RelayNode,
		Detail:    "wake packet sent and node became reachable",
	}, nil
}

func (e *Engine) upNode(ctx context.Context, nodeID string, node config.NodeConfig, opts ActionOptions) (ActionResult, error) {
	res := ActionResult{
		Node:      nodeID,
		Operation: "up",
		DryRun:    opts.DryRun,
		Forced:    opts.Force,
	}

	wakeRes, wakeErr := e.wakeNode(ctx, nodeID, node, opts.DryRun)
	res.Wake = &wakeRes
	if wakeErr != nil {
		res.Detail = wakeErr.Error()
		return res, wakeErr
	}

	tx, txErr := e.resolveTransport(nodeID)
	if txErr != nil {
		res.Detail = txErr.Error()
		return res, txErr
	}

	if !opts.Force && wakeRes.Reachable && len(e.Guardrails) > 0 && node.Guardrails != nil {
		evals, evalErr := guardrail.EvaluateAll(ctx, tx, guardrailRequirement(node.Guardrails), e.Guardrails)
		res.Guardrails = toGuardrailResults(evals)
		if failedErr := checkGuardrailsPassed(nodeID, evals, evalErr); failedErr != nil {
			res.Detail = failedErr.Error()
			return res, failedErr
		}
	}

	wIDs := sortedWorkloadIDs(node.Workloads)
	if len(wIDs) == 0 {
		if opts.DryRun && !wakeRes.Reachable {
			res.Detail = "would wake node; no workloads configured"
		} else {
			res.Detail = "no workloads configured"
		}
		return res, nil
	}

	for _, wID := range wIDs {
		wCfg := node.Workloads[wID]
		wl, sup, resolveErr := e.resolveWorkloadAndSupervisor(nodeID, node, wID, wCfg)
		if resolveErr != nil {
			res.Detail = resolveErr.Error()
			return res, resolveErr
		}

		if opts.DryRun {
			detail := fmt.Sprintf("would start via %s supervisor", sup.Type())
			if !wakeRes.Reachable && !opts.Force && node.Guardrails != nil {
				detail += " (after wake and guardrail checks)"
			}
			res.Workloads = append(res.Workloads, WorkloadActionResult{
				ID:     wID,
				Type:   wCfg.Type,
				Action: "would-start",
				Detail: detail,
			})
			continue
		}

		inst := workloadInstance(wID, wCfg)
		if err := wl.Up(ctx, tx, sup, inst); err != nil {
			wrapped := fmt.Errorf("up node %q workload %q: %w", nodeID, wID, err)
			res.Detail = wrapped.Error()
			return res, wrapped
		}
		res.Workloads = append(res.Workloads, WorkloadActionResult{
			ID:     wID,
			Type:   wCfg.Type,
			Action: "started",
			Detail: fmt.Sprintf("started via %s supervisor", sup.Type()),
		})
	}

	return res, nil
}

func (e *Engine) resolveTransport(nodeID string) (transport.Transport, error) {
	tx, ok := e.Transports[nodeID]
	if !ok || tx == nil {
		return nil, fmt.Errorf("node %q: transport is not configured", nodeID)
	}
	return tx, nil
}

func (e *Engine) resolveWorkloadAndSupervisor(
	nodeID string,
	node config.NodeConfig,
	wID string,
	wCfg config.WorkloadConfig,
) (workload.Workload, supervisor.Supervisor, error) {
	wl, ok := e.Workloads[wCfg.Type]
	if !ok || wl == nil {
		return nil, nil, fmt.Errorf("node %q workload %q: unsupported workload type %q", nodeID, wID, wCfg.Type)
	}

	// Command-based ("exec") workloads run via PID/drain-latch files, which only
	// the "exec" supervisor implements; service/plugin workloads use the node's supervisor.
	supType := ""
	if wCfg.Type == workload.TypeExec {
		supType = supervisor.TypeExec
	} else if node.Supervisor != nil {
		supType = strings.TrimSpace(node.Supervisor.Type)
	}
	if supType == "" {
		return nil, nil, fmt.Errorf("node %q workload %q (%s): supervisor configuration is required", nodeID, wID, wCfg.Type)
	}

	sup, ok := e.Supervisors[supType]
	if !ok || sup == nil {
		return nil, nil, fmt.Errorf("node %q workload %q: supervisor %q is not configured", nodeID, wID, supType)
	}
	return wl, sup, nil
}

func checkGuardrailsPassed(nodeID string, evals []guardrail.Evaluation, evalErr error) error {
	var failures []string
	for _, ev := range evals {
		if !ev.Passed {
			if ev.Detail != "" {
				failures = append(failures, fmt.Sprintf("%s: %s", ev.Name, ev.Detail))
			} else {
				failures = append(failures, ev.Name)
			}
		}
	}
	if len(failures) == 0 && evalErr == nil {
		return nil
	}
	if len(failures) == 0 && evalErr != nil {
		return fmt.Errorf("up node %q blocked by guardrail error: %w (pass --force to override)", nodeID, evalErr)
	}
	if evalErr != nil {
		return fmt.Errorf("up node %q blocked by failed guardrail(s): %s (%w; pass --force to override)",
			nodeID, strings.Join(failures, "; "), evalErr)
	}
	return fmt.Errorf("up node %q blocked by failed guardrail(s): %s (pass --force to override)",
		nodeID, strings.Join(failures, "; "))
}

func toGuardrailResults(evals []guardrail.Evaluation) []GuardrailResult {
	if len(evals) == 0 {
		return nil
	}
	out := make([]GuardrailResult, 0, len(evals))
	for _, ev := range evals {
		out = append(out, GuardrailResult{
			Name:    ev.Name,
			Passed:  ev.Passed,
			Detail:  ev.Detail,
			Skipped: ev.Skipped,
		})
	}
	return out
}

func guardrailRequirement(g *config.GuardrailConfig) guardrail.Requirement {
	if g == nil {
		return guardrail.Requirement{}
	}
	return guardrail.Requirement{
		MinFreeDiskGiB:  g.MinFreeDiskGiB,
		MinFreeRAMMiB:   g.MinFreeRAMMiB,
		MinFreeSwapMiB:  g.MinFreeSwapMiB,
		RequiresACPower: g.RequiresACPower,
	}
}

func powerTarget(nodeID string, p *config.PowerConfig) (power.Target, error) {
	if p == nil {
		return power.Target{}, nil
	}
	wakeTimeout := DefaultWakeTimeout
	if strings.TrimSpace(p.WakeTimeout) != "" {
		d, err := time.ParseDuration(p.WakeTimeout)
		if err != nil {
			return power.Target{}, fmt.Errorf("node %q invalid wake_timeout %q: %w", nodeID, p.WakeTimeout, err)
		}
		wakeTimeout = d
	}
	return power.Target{
		NodeID:      nodeID,
		MAC:         p.MAC,
		Broadcast:   p.Broadcast,
		Port:        p.Port,
		RelayNode:   p.RelayNode,
		WakeTimeout: wakeTimeout,
	}, nil
}

func workloadInstance(wID string, wCfg config.WorkloadConfig) workload.Instance {
	slots := wCfg.Slots
	if slots == 0 {
		slots = 1
	}
	return workload.Instance{
		ID:   wID,
		Type: wCfg.Type,
		Supervisor: supervisor.Spec{
			Unit:       wCfg.Unit,
			Slots:      slots,
			DrainLatch: wCfg.DrainLatch,
			Command:    slices.Clone(wCfg.Command),
		},
		Options: maps.Clone(wCfg.Options),
	}
}

func sortedNodeIDs(nodes map[string]config.NodeConfig) []string {
	ids := make([]string, 0, len(nodes))
	for id := range nodes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func sortedWorkloadIDs(workloads map[string]config.WorkloadConfig) []string {
	ids := make([]string, 0, len(workloads))
	for id := range workloads {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
