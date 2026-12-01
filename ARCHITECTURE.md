# Anton Architecture (`ARCHITECTURE.md`)

## 1. Overview & Goals

Anton is a clean-room, single-binary Go framework for managing a **lazy compute cluster**: heterogeneous personal machines (Linux, macOS, Windows/WSL2) that remain powered down or asleep until needed, wake on demand via **Wake-on-LAN**, run pluggable workloads within explicit resource guardrails, and drain cleanly.

### Core Invariants
1. **Zero Workload Hardcoding**: Core packages (`config`, `transport`, `power`, `guardrail`, `supervisor`, `engine`) have zero knowledge of GitHub Actions or any specific downstream workload.
2. **Stateless CLI Control Plane (v1)**: `anton` probes live node state on demand rather than maintaining a stateful master database or consensus quorum. The `internal/engine` package is structured so a future `anton daemon` can wrap the exact same engine without breaking changes.
3. **Agentless First**: Worker nodes require only `sshd` (and optionally `cloudflared`)—no custom HTTP agent is required in v1.
4. **Hibernation-Safe State**: Because nodes regularly enter S3 suspend or S4 hibernation, cached state is never trusted across wake cycles. Supervisors and probes must re-verify live unit/process/lock state on every call and recover stale locks safely.

---

## 2. Four-Layer Architecture & Seams

```text
+-------------------------------------------------------------------+
|                        CLI Control Plane                          |
|         anton list | status | wake | up | drain | off             |
+-------------------------------------------------------------------+
                                  |
                                  v
+-------------------------------------------------------------------+
|                       internal/engine                             |
|       Stateless orchestrator + cluster.yaml inventory             |
+-------------------------------------------------------------------+
       |                |                 |                |
       v                v                 v                v
+------------+   +-------------+   +-------------+   +-------------+
|  Power     |   | Transport   |   | Guardrail   |   | Supervisor  |
|  Driver    |   |             |   |             |   | & Workload  |
+------------+   +-------------+   +-------------+   +-------------+
| - wol      |   | - local     |   | - disk      |   | - systemd-  |
|   (direct  |   | - ssh       |   | - ram/swap  |   |   user      |
|   + relay) |   | - cloudflared|  | - ac-power  |   | - launchd   |
|            |   |   -ssh      |   |             |   | - exec      |
+------------+   +-------------+   +-------------+   +-------------+
                                                           ^
                                                           |
                                              +------------------------+
                                              | Workload Plugins       |
                                              | - generic service/exec |
                                              | - github-actions (M2)  |
                                              +------------------------+
```

### 2.1 Configurable Transports (`internal/transport`)
- **`local`**: Executes directly on the host running `anton`.
- **`ssh`**: Invokes system `ssh` so `~/.ssh/config`, `ssh-agent`, and Tailscale SSH work automatically.
- **`cloudflared-ssh`**: Uses `ssh` with `ProxyCommand=cloudflared access ssh --hostname <host>` for zero-port remote access behind Cloudflare Access.

### 2.2 Wake-on-LAN Power Lifecycle (`internal/power`)
- **`wol` Driver (v1 Scope)**: Constructs and transmits standard 102-byte UDP magic packets (`6 × 0xFF` followed by `16 × MAC`).
- **Direct vs. `relay_node`**: When the CLI is on the same LAN, `anton` sends the UDP broadcast directly. When off-LAN (e.g., connecting over `cloudflared-ssh`), `anton` transparently relays the magic packet through an awake `relay_node` peer over that peer's `Transport`.
- **Wake + Drain Scope**: In v1, `anton` handles **wake → readiness probe → workload start → graceful drain → workload stop**. Native OS power timers handle putting machines back to sleep/hibernation, while all `PowerDriver` and `Supervisor` interfaces are designed to remain hibernation-safe.

### 2.3 Guardrails (`internal/guardrail`)
Pre-flight host headroom probes run over `Transport` before workloads start:
- Minimum free disk (`min_free_disk_gib`)
- Minimum free RAM (`min_free_ram_mib`) and swap headroom (`min_free_swap_mib`)
- AC power check (`requires_ac_power`, e.g., for laptops)

### 2.4 Supervisors & Hybrid Workload Seam (`internal/supervisor`, `internal/workload`)
- **`systemd-user`**: Manages `systemd --user` units (including templated multi-slot `@.service` units) on Linux and WSL2.
- **`launchd`**: Manages `launchctl` user agents on macOS.
- **`exec`**: Generic command/process lifecycle hook with drain-latch file support so any custom script or tool can be orchestrated without recompiling `anton`.
- **Downstream Plugins**: First-party plugins (starting with Milestone 2's GitHub Actions ephemeral runner plugin) implement the `workload.Workload` Go interface.

---

## 3. Two-Tier Verification Strategy

1. **Tier 1 (Machine Gate — GitHub-Hosted CI)**:
   - `go vet ./...`
   - `go test -race -v ./...` on `ubuntu-latest` and `macos-latest`
   - Cross-compilation verification (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `windows/amd64`)
2. **Tier 2 (Behavioral Runtime Proof & E2E)**:
   - Real compiled binary smoke execution (`anton version`, `anton help`, invalid command exit codes).
   - Loopback UDP socket tests capturing real 102-byte Wake-on-LAN magic packets.
   - Local `exec` / `launchd` / `systemd-user` lifecycle integration and E2E test suite once core CLI commands are implemented, plus live home-cluster smoke tests using a gitignored `cluster.yaml`.

---

## 4. Decisions Intentionally Deferred

To keep Milestone 1 focused on rock-solid core idioms and Wake-on-LAN reliability, the following capabilities are intentionally deferred:

- **`anton daemon` & Automated Demand Triggers**: Background daemon mode, GitHub `workflow_job` webhook/poller triggers, scheduled windows, and any future on-demand HTTP/API triggers (such as Wake-on-HTTP proxies) are deferred until the CLI + Wake-on-LAN core and GitHub Actions plugin are proven.
- **Active Remote Sleep / Hibernate Execution**: Remote `sleep`/`hibernate` commands and interactive user-idle detection are deferred while native OS power management handles idle sleep.
- **Multi-Anchor Failover / Leader Election**: Priority-ordered active/passive anchor lease failover (no Raft quorum) is deferred until `daemon` mode is introduced.
- **Native Windows Services (SCM) & HTTP/mTLS Node Agent**: Deferred to future `Supervisor` and `Transport` implementations.
