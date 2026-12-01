# Anton

**Project-agnostic lazy compute cluster framework for waking, orchestrating, and draining idle personal machines on demand.**

Most self-hosted orchestration tools assume either always-on servers or cloud VMs. **Anton** targets heterogeneous spare computers (Linux, macOS, Windows/WSL2) that stay asleep at ~0–2W until demand arrives, wake via **Wake-on-LAN** (direct LAN broadcast or relayed through an awake peer), verify host headroom guardrails, run pluggable workloads, and drain gracefully so native OS power management can put them back to sleep.

## Core Design Principles

- **Workload-Agnostic Core**: Core idioms (`Transport`, `PowerDriver`, `Guardrail`, `Supervisor`, `Workload`) contain zero hardcoded runners or project assumptions. Generic `service`/`exec` workloads work out of the box, and domain plugins (such as GitHub Actions ephemeral runners) attach cleanly.
- **Wake-on-LAN First**: Hardware wake is centered on standard Layer-2 Wake-on-LAN magic packets, with transparent `relay_node` forwarding when your CLI is off-LAN.
- **CLI-First Stateless Control Plane**: In v1, the `anton` CLI is the entire control plane—no mandatory always-on master node or consensus quorum required. Every operation probes live node state so OS sleep/hibernation never leaves stale local assumptions.
- **Agentless Transports**: Supports `local`, `ssh` (LAN, Tailscale, `~/.ssh/config`), and `cloudflared-ssh` (`cloudflared access ssh` ProxyCommand) without requiring a custom HTTP daemon on worker nodes.
- **Single Static Binary**: Built in Go with zero runtime dependencies on target nodes.

## Quickstart

Requires Go 1.25+:

```bash
git clone https://github.com/jpsoftwareassociates/anton.git
cd anton
go build -o anton ./cmd/anton
./anton version
./anton help
```

Copy [`examples/cluster.example.yaml`](examples/cluster.example.yaml) to `cluster.yaml` (gitignored by default) to define your cluster inventory.

## Planned CLI Surface (Milestone 1)

```text
anton list                  # List configured nodes and capability tags
anton status [node|--tag]   # Probe live reachability, headroom, and workload state
anton wake <node|--tag>     # Send Wake-on-LAN (direct or via relay_node) and wait for readiness
anton up <node|--tag>       # Wake if needed, evaluate guardrails, and start workloads
anton drain <node|--tag>    # Gracefully drain workloads without killing active jobs
anton off <node|--tag>      # Stop/unload workloads cleanly
```

## Live Home-Cluster Smoke Protocol

After building `anton`, operators can verify a real local cluster inventory using a gitignored `cluster.yaml`:

```bash
cp examples/cluster.example.yaml cluster.yaml
# Edit cluster.yaml with your real hostnames, MAC addresses, and workloads.

./anton list                    # Verify parsed node IDs, tags, transports, and workloads
./anton status                  # Probe live reachability, guardrails, and current workload state
./anton wake <node>             # Send Wake-on-LAN (direct or via relay_node) and wait until reachable
./anton up --dry-run <node>     # Preview wake, guardrail checks, and start plan without mutating state
```

Once the `--dry-run` plan matches expectations, run `./anton up <node>` to start workloads, `./anton drain <node>` to set the drain latch gracefully, and `./anton off <node>` to stop workloads cleanly.

## Roadmap

- **Milestone 1 (`v0.1.0`) — Core Framework MVP**: Declarative `cluster.yaml` loader, `local`/`ssh`/`cloudflared-ssh` transports, Wake-on-LAN + peer relay, headroom guardrails, `systemd-user`/`launchd`/`exec` supervisors, CLI engine, and E2E verification suite.
- **Milestone 2 (`v0.2.0`) — GitHub Actions Plugin**: Ephemeral runner workload plugin (App token minting, multi-slot isolation, external warm caches, pre/post-job scrubbing) and node bootstrapper.

See [ARCHITECTURE.md](ARCHITECTURE.md) for the full design specification and intentionally deferred capabilities.

## License

Apache License 2.0 — see [LICENSE](LICENSE).
